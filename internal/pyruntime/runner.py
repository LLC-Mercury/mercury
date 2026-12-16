# Mercury's Python runner: one process, one run.
#
# Mercury starts this program ahead of time (a "warm spare"), it prints one
# line saying it is ready, then reads ONE job line from stdin
#   {"code": "...", "inputs": {...}, "log_path": "..."}
# runs main(inputs) and prints ONE reply line
#   {"outputs": {...}}  or  {"error": {"kind": "error", "message": "..."}}
# and exits. Nothing is shared between runs: the next run is a new process.
#
# What the code prints (stdout and stderr) goes to the file named by log_path,
# capped; Mercury reads it back, also when the run is killed. The protocol
# runs over private copies of the original stdin/stdout, so the code cannot
# write into it by printing, not even from C extensions.
#
# This is hygiene, not a security boundary: the audit hook and the resource
# limits below stop honest mistakes and casual misuse, not hostile code.
import io
import json
import os
import sys

MEMORY_MB = int(os.environ.get("MERCURY_PY_MEMORY_MB", "0") or 0)
NETWORK = os.environ.get("MERCURY_PY_NETWORK", "") == "1"
MAX_LOG = 64 << 10
MAX_RESULT = 16 << 20

try:  # POSIX only; on Windows the memory limit is a Job Object set by Mercury
    import resource
except ImportError:
    resource = None


def _limits():
    if resource is None:
        return
    if MEMORY_MB > 0:
        lim = MEMORY_MB << 20
        for name in ("RLIMIT_AS", "RLIMIT_DATA"):
            which = getattr(resource, name, None)
            if which is None:
                continue
            try:
                resource.setrlimit(which, (lim, lim))
                break
            except (ValueError, OSError):
                continue
    for name, soft in (("RLIMIT_CORE", 0), ("RLIMIT_FSIZE", 256 << 20), ("RLIMIT_NOFILE", 256)):
        which = getattr(resource, name, None)
        if which is None:
            continue
        try:
            cur_soft, hard = resource.getrlimit(which)
            if hard != resource.RLIM_INFINITY:
                soft = min(soft, hard)
            if cur_soft == resource.RLIM_INFINITY or cur_soft > soft:
                resource.setrlimit(which, (soft, hard))
        except (ValueError, OSError):
            pass


_limits()

# Private copies of the protocol channel; fds 0, 1, 2 go to the null device.
_inp = os.fdopen(os.dup(0), "r", encoding="utf-8")
_out = os.fdopen(os.dup(1), "w", encoding="utf-8", newline="\n")
_null = os.open(os.devnull, os.O_RDWR)
for _fd in (0, 1, 2):
    os.dup2(_null, _fd)
os.close(_null)


def _send(obj):
    _out.write(json.dumps(obj, allow_nan=False) + "\n")
    _out.flush()


class _Log(io.TextIOBase):
    """sys.stdout and sys.stderr of the code: a capped file."""

    def __init__(self):
        self.f = None
        self.n = 0
        self.cut = False

    def open(self, path):
        self.f = open(path, "wb", buffering=0)

    def writable(self):
        return True

    def isatty(self):
        return False

    @property
    def encoding(self):
        return "utf-8"

    def write(self, s):
        if not isinstance(s, str):
            s = str(s)
        n = len(s)
        if self.f is None or self.cut or not s:
            return n
        b = s.encode("utf-8", "replace")
        room = MAX_LOG - self.n
        if len(b) > room:
            b = b[: max(room, 0)]
            self.cut = True
        try:
            self.f.write(b)
            self.n += len(b)
            if self.cut:
                self.f.write(("\n[log cut: over %d KB]" % (MAX_LOG >> 10)).encode("utf-8"))
        except OSError:
            pass
        return n

    def flush(self):
        pass


_BLOCKED = {
    "subprocess.Popen", "os.system", "os.exec", "os.posix_spawn", "os.spawn",
    "os.fork", "os.forkpty", "os.startfile",
}
_NET = {
    "socket.connect", "socket.bind", "socket.sendto", "socket.sendmsg",
    "socket.getaddrinfo", "socket.gethostbyname", "socket.gethostbyaddr", "socket.getnameinfo",
}


def _hook(event, args):
    if event in _BLOCKED:
        raise PermissionError("Mercury: starting other programs is not allowed in a Python step (%s)" % event)
    if not NETWORK and event in _NET:
        raise PermissionError("Mercury: network access is off for Python steps (%s); the administrator can set MERCURY_PYTHON_NETWORK=true" % event)


def _fail(kind, message):
    _send({"error": {"kind": kind, "message": message}})
    _out.close()
    os._exit(0)


def _describe(exc):
    import traceback

    tb = exc.__traceback__
    while tb is not None and tb.tb_frame.f_code.co_filename != "<step>":
        tb = tb.tb_next
    if tb is None:  # a syntax error, or an error before the code ran: no step frames to show
        text = "".join(traceback.format_exception_only(type(exc), exc)).strip()
    else:
        text = "".join(traceback.format_exception(type(exc), exc, tb)).strip()
    if len(text) > 4000:
        text = "..." + text[-4000:]
    return text


def _main():
    _send({"ready": True, "python": "%d.%d.%d" % sys.version_info[:3]})
    line = _inp.readline()
    if not line:
        os._exit(0)  # the pool closed us: nothing to run
    log = _Log()
    try:
        job = json.loads(line)
        code, inputs = job["code"], job["inputs"]
        if not isinstance(code, str) or not isinstance(inputs, dict):
            raise ValueError("bad job")
        log.open(job["log_path"])
    except Exception as e:  # a job Mercury could not have sent
        _fail("error", "bad job: %s" % e)
    sys.stdin = io.StringIO("")
    sys.stdout = sys.stderr = log
    sys.addaudithook(_hook)
    try:
        ns = {"__name__": "__mercury_step__"}
        exec(compile(code, "<step>", "exec"), ns)
        fn = ns.get("main")
        if not callable(fn):
            _fail("error", "the code must define def main(inputs: dict) -> dict")
        res = fn(inputs)
        if not isinstance(res, dict):
            _fail("error", "main must return a dict, not %s" % type(res).__name__)
        try:
            body = json.dumps(res, allow_nan=False)
        except (TypeError, ValueError, RecursionError) as e:
            _fail("error", "the result of main is not JSON: %s" % e)
        if len(body) > MAX_RESULT:
            _fail("error", "the result of main is over %d MB" % (MAX_RESULT >> 20))
        _out.write('{"outputs": ' + body + "}\n")
        _out.flush()
    except SystemExit as e:
        _fail("error", "the code called exit(%s)" % (e.code,))
    except BaseException as e:  # includes MemoryError
        _fail("error", _describe(e))
    _out.close()
    os._exit(0)


_main()
