#!/usr/bin/env python3
"""Mercury Python sidecar: the reference server for the flow step "Python".

One file, Python standard library only. Protocol (see docs/python-sidecar.md):

    GET  /health  ->  {"ok": true, "python": "3.12.3", "packages": [...], "limits": {...}}
    POST /run     <-  {"code": "...", "inputs": {...}, "timeout_ms": 5000}
                  ->  {"outputs": {...} | null, "logs": "...", "error": null | {"kind": "timeout|error", "message": "..."}}

The code defines `def main(inputs: dict) -> dict`. Every job runs in its own
Python subprocess (a fresh interpreter, a fresh temporary directory as its
working directory, a minimal environment) that is killed on timeout. Where
the OS supports it (Linux and other POSIX systems) the subprocess also gets
resource limits: memory, CPU seconds, file size, open files.

What this is NOT: a sandbox. The code can still read any file the sidecar's
user can read and use the network. Isolation is the container's job: run the
sidecar in a container with a read-only root file system, a non-root user,
no secrets, dropped capabilities and an egress policy you are happy with
(see sidecar/python/Dockerfile). Do not run it on a host that holds secrets
you would not give to every person who can edit a flow.

Settings (environment variables):

    MERCURY_SIDECAR_HOST         address to listen on        (default 127.0.0.1)
    MERCURY_SIDECAR_PORT         port                        (default 8800)
    MERCURY_SIDECAR_TOKEN        if set, every request except a bare /health
                                 must send "Authorization: Bearer <token>"
    MERCURY_SIDECAR_MAX_JOBS     jobs running at once        (default 4)
    MERCURY_SIDECAR_MEMORY_MB    address-space limit per job (default 512; 0 = none)
    MERCURY_SIDECAR_MAX_TIMEOUT_MS  longest a job may ask for (default 30000)
"""
import hmac
import http.server
import json
import os
import platform
import shutil
import socketserver
import subprocess
import sys
import tempfile
import threading

try:  # POSIX only
    import resource
except ImportError:  # pragma: no cover - Windows
    resource = None

MAX_BODY = 8 << 20  # request body, bytes
MAX_OUTPUT = 16 << 20  # the JSON a job may return, bytes
MAX_LOGS = 64 << 10  # what is kept of a job's printed text, bytes
DEFAULT_TIMEOUT_MS = 5000

# The program of the job subprocess. It reads {"code", "inputs"} from stdin,
# runs main(inputs), and writes the result as JSON to the file named in
# argv[1]; whatever the code prints (stdout and stderr) is the job's log.
RUNNER = r'''
import json, sys, traceback
job = json.load(sys.stdin)
out_path = sys.argv[1]
def finish(result):
    with open(out_path, "w", encoding="utf-8") as f:
        json.dump(result, f, allow_nan=False)
    sys.stdout.flush()
    sys.stderr.flush()
try:
    ns = {"__name__": "__mercury_step__"}
    exec(compile(job["code"], "<step>", "exec"), ns)
    main = ns.get("main")
    if not callable(main):
        finish({"error": "the code must define def main(inputs: dict) -> dict"})
        sys.exit(0)
    res = main(job["inputs"])
    if not isinstance(res, dict):
        finish({"error": "main must return a dict, not " + type(res).__name__})
        sys.exit(0)
    try:
        json.dumps(res, allow_nan=False)
    except (TypeError, ValueError) as e:
        finish({"error": "the result of main is not JSON: " + str(e)})
        sys.exit(0)
    finish({"outputs": res})
except SystemExit:
    raise
except BaseException:
    tb = traceback.format_exc().splitlines()
    # Drop the runner's own frames: show the user's code and the error.
    keep = [l for i, l in enumerate(tb) if not (l.startswith("  File \"<string>\"") or (i > 0 and tb[i - 1].startswith("  File \"<string>\"") and l.startswith("    ")))]
    finish({"error": "\n".join(keep[-12:])})
'''


class Settings:
    def __init__(self, env=None):
        env = os.environ if env is None else env
        self.host = env.get("MERCURY_SIDECAR_HOST", "127.0.0.1")
        self.port = int(env.get("MERCURY_SIDECAR_PORT", "8800"))
        self.token = env.get("MERCURY_SIDECAR_TOKEN", "")
        self.max_jobs = max(1, int(env.get("MERCURY_SIDECAR_MAX_JOBS", "4")))
        self.memory_mb = int(env.get("MERCURY_SIDECAR_MEMORY_MB", "512"))
        self.max_timeout_ms = int(env.get("MERCURY_SIDECAR_MAX_TIMEOUT_MS", "30000"))


def installed_packages():
    try:
        from importlib import metadata
        names = sorted({"%s %s" % (d.metadata["Name"], d.version) for d in metadata.distributions() if d.metadata["Name"]},
                       key=str.lower)
        return names[:500]
    except Exception:  # pragma: no cover
        return []


def _limits(settings, timeout_s):
    """A function for subprocess preexec_fn that sets resource limits (POSIX)."""
    def apply():
        os.setsid()
        if settings.memory_mb > 0:
            mem = settings.memory_mb << 20
            resource.setrlimit(resource.RLIMIT_AS, (mem, mem))
        cpu = int(timeout_s) + 2
        resource.setrlimit(resource.RLIMIT_CPU, (cpu, cpu))
        resource.setrlimit(resource.RLIMIT_FSIZE, (MAX_OUTPUT * 2, MAX_OUTPUT * 2))
        resource.setrlimit(resource.RLIMIT_NOFILE, (128, 128))
        resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    return apply


def _kill(proc):
    try:
        if resource is not None:
            import signal
            os.killpg(proc.pid, signal.SIGKILL)
        else:  # pragma: no cover - Windows
            proc.kill()
    except (ProcessLookupError, PermissionError, OSError):
        try:
            proc.kill()
        except OSError:
            pass


def _clip_logs(data):
    text = data[:MAX_LOGS].decode("utf-8", "replace")
    if len(data) > MAX_LOGS:
        text += "\n[log cut: over %d KB]" % (MAX_LOGS >> 10)
    return text


def run_job(settings, code, inputs, timeout_ms):
    """Run one job. Returns the reply dict of POST /run."""
    timeout_ms = max(100, min(int(timeout_ms), settings.max_timeout_ms))
    timeout_s = timeout_ms / 1000.0
    work = tempfile.mkdtemp(prefix="mercury-job-")
    out_path = os.path.join(work, "result.json")
    env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "PYTHONIOENCODING": "utf-8", "PYTHONDONTWRITEBYTECODE": "1",
           "PYTHONUNBUFFERED": "1", "HOME": work, "TMPDIR": work, "LANG": "C.UTF-8"}
    if os.name == "nt":  # pragma: no cover
        env["SYSTEMROOT"] = os.environ.get("SYSTEMROOT", "")
    kwargs = {}
    if resource is not None:
        kwargs["preexec_fn"] = _limits(settings, timeout_s)
    try:
        proc = subprocess.Popen([sys.executable, "-I", "-c", RUNNER, out_path], stdin=subprocess.PIPE,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, cwd=work, env=env, **kwargs)
        try:
            data, _ = proc.communicate(json.dumps({"code": code, "inputs": inputs}).encode("utf-8"), timeout=timeout_s)
        except subprocess.TimeoutExpired:
            _kill(proc)
            data, _ = proc.communicate()
            return {"outputs": None, "logs": _clip_logs(data or b""),
                    "error": {"kind": "timeout", "message": "the code ran longer than %g s" % timeout_s}}
        logs = _clip_logs(data or b"")
        if os.path.exists(out_path):
            if os.path.getsize(out_path) > MAX_OUTPUT:
                return {"outputs": None, "logs": logs, "error": {"kind": "error", "message": "the result is over %d MB" % (MAX_OUTPUT >> 20)}}
            with open(out_path, encoding="utf-8") as f:
                res = json.load(f)
            if "error" in res:
                return {"outputs": None, "logs": logs, "error": {"kind": "error", "message": res["error"]}}
            return {"outputs": res["outputs"], "logs": logs, "error": None}
        # No result: the process died (memory limit, killed, syntax error before the runner ran…).
        why = "the code stopped without a result (exit code %s)" % proc.returncode
        if proc.returncode is not None and proc.returncode < 0:
            why = "the code was killed by signal %d (out of memory or CPU time?)" % -proc.returncode
        elif "MemoryError" in logs:
            why = "the code ran out of memory"
        return {"outputs": None, "logs": logs, "error": {"kind": "error", "message": why}}
    finally:
        shutil.rmtree(work, ignore_errors=True)


class Handler(http.server.BaseHTTPRequestHandler):
    server_version = "MercurySidecar"
    sys_version = ""
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):  # no access log of bodies; one short line
        sys.stderr.write("%s %s\n" % (self.address_string(), fmt % args))

    def _send(self, status, body):
        raw = json.dumps(body).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def _authorized(self):
        token = self.server.settings.token
        if not token:
            return True
        got = self.headers.get("Authorization", "")
        return hmac.compare_digest(got.encode(), ("Bearer " + token).encode())

    def do_GET(self):
        if self.path.split("?")[0] != "/health":
            return self._send(404, {"error": "not found"})
        s = self.server.settings
        body = {"ok": True, "python": platform.python_version()}
        if self._authorized():  # the package list only for those who may run code
            body.update(platform=platform.platform(), packages=installed_packages(),
                        limits={"memory_mb": s.memory_mb if resource is not None else 0, "max_jobs": s.max_jobs,
                                "max_timeout_ms": s.max_timeout_ms, "max_output_bytes": MAX_OUTPUT})
        self._send(200, body)

    def do_POST(self):
        if self.path.split("?")[0] != "/run":
            return self._send(404, {"error": "not found"})
        if not self._authorized():
            return self._send(401, {"error": "bad or missing token"})
        try:
            length = int(self.headers.get("Content-Length", "-1"))
        except ValueError:
            length = -1
        if length < 0:
            return self._send(411, {"error": "Content-Length is required"})
        if length > MAX_BODY:
            self.close_connection = True
            return self._send(413, {"error": "the request is over %d MB" % (MAX_BODY >> 20)})
        try:
            req = json.loads(self.rfile.read(length))
            code, inputs = req["code"], req.get("inputs") or {}
            if not isinstance(code, str) or not isinstance(inputs, dict):
                raise ValueError
            timeout_ms = int(req.get("timeout_ms") or DEFAULT_TIMEOUT_MS)
        except (ValueError, KeyError, TypeError):
            return self._send(400, {"error": "the body must be JSON: {code: string, inputs: object, timeout_ms: number}"})
        if not self.server.slots.acquire(blocking=False):
            return self._send(429, {"error": "busy: %d jobs are running" % self.server.settings.max_jobs})
        try:
            self._send(200, run_job(self.server.settings, code, inputs, timeout_ms))
        finally:
            self.server.slots.release()


class Server(socketserver.ThreadingMixIn, http.server.HTTPServer):
    daemon_threads = True
    allow_reuse_address = True

    def __init__(self, settings):
        super().__init__((settings.host, settings.port), Handler)
        self.settings = settings
        self.slots = threading.BoundedSemaphore(settings.max_jobs)


def main():
    settings = Settings()
    server = Server(settings)
    if not settings.token and settings.host not in ("127.0.0.1", "localhost", "::1"):
        sys.stderr.write("warning: listening on %s without MERCURY_SIDECAR_TOKEN: anyone who can reach this port can run code\n" % settings.host)
    sys.stderr.write("mercury sidecar: python %s on http://%s:%d (resource limits: %s)\n" % (
        platform.python_version(), settings.host, server.server_address[1], "on" if resource is not None else "not available on this OS"))
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
