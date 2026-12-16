"""Tests for mercury_sidecar.py. Run: python -m unittest   (from sidecar/python)"""
import json
import threading
import unittest
import urllib.error
import urllib.request

import mercury_sidecar as ms


def start(**env):
    base = {"MERCURY_SIDECAR_HOST": "127.0.0.1", "MERCURY_SIDECAR_PORT": "0"}
    base.update(env)
    server = ms.Server(ms.Settings(base))
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return server


def call(server, method, path, body=None, token=None):
    url = "http://127.0.0.1:%d%s" % (server.server_address[1], path)
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(url, data=data, method=method, headers={"Content-Type": "application/json"})
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=30) as r:
            return r.status, json.loads(r.read())
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read())


class SidecarTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()

    def run_code(self, code, inputs=None, timeout_ms=5000, server=None):
        status, body = call(server or self.server, "POST", "/run", {"code": code, "inputs": inputs or {}, "timeout_ms": timeout_ms})
        self.assertEqual(status, 200, body)
        return body

    def test_health(self):
        status, body = call(self.server, "GET", "/health")
        self.assertEqual(status, 200)
        self.assertTrue(body["ok"])
        self.assertRegex(body["python"], r"^3\.\d+")
        self.assertIsInstance(body["packages"], list)
        self.assertIn("max_jobs", body["limits"])

    def test_runs_main_with_inputs(self):
        r = self.run_code("def main(inputs):\n    return {'sum': inputs['a'] + inputs['b'], 'name': 'ж'}", {"a": 2, "b": 3})
        self.assertEqual(r["outputs"], {"sum": 5, "name": "ж"})
        self.assertIsNone(r["error"])

    def test_logs_are_stdout_and_stderr(self):
        r = self.run_code("import sys\ndef main(inputs):\n    print('hello')\n    print('warn', file=sys.stderr)\n    return {}")
        self.assertIn("hello", r["logs"])
        self.assertIn("warn", r["logs"])
        self.assertEqual(r["outputs"], {})

    def test_printing_cannot_forge_a_result(self):
        r = self.run_code("def main(inputs):\n    print('{\"outputs\": {\"x\": 1}}')\n    return {'x': 2}")
        self.assertEqual(r["outputs"], {"x": 2})

    def test_exception_is_an_error_with_the_line(self):
        r = self.run_code("def main(inputs):\n    return {'x': 1 / 0}")
        self.assertIsNone(r["outputs"])
        self.assertEqual(r["error"]["kind"], "error")
        self.assertIn("ZeroDivisionError", r["error"]["message"])
        self.assertIn("line 2", r["error"]["message"])

    def test_syntax_error(self):
        r = self.run_code("def main(inputs:\n    return {}")
        self.assertEqual(r["error"]["kind"], "error")
        self.assertIn("SyntaxError", r["error"]["message"])

    def test_no_main_and_wrong_result(self):
        self.assertIn("def main", self.run_code("x = 1")["error"]["message"])
        self.assertIn("dict", self.run_code("def main(inputs):\n    return [1]")["error"]["message"])
        self.assertIn("not JSON", self.run_code("def main(inputs):\n    return {'x': object()}")["error"]["message"])
        self.assertIn("not JSON", self.run_code("def main(inputs):\n    return {'x': float('nan')}")["error"]["message"])

    def test_timeout_kills_the_job(self):
        r = self.run_code("import time\ndef main(inputs):\n    print('start', flush=True)\n    time.sleep(30)\n    return {}", timeout_ms=700)
        self.assertEqual(r["error"]["kind"], "timeout")
        self.assertIn("start", r["logs"])

    def test_jobs_do_not_share_state(self):
        self.run_code("open('left.txt', 'w').write('x')\ndef main(inputs):\n    return {}")
        r = self.run_code("import os\ndef main(inputs):\n    return {'there': os.path.exists('left.txt')}")
        self.assertEqual(r["outputs"], {"there": False})

    def test_secrets_of_the_sidecar_are_not_in_the_job_environment(self):
        import os
        os.environ["MERCURY_SIDECAR_TOKEN_TEST"] = "hunter2"
        try:
            r = self.run_code("import os\ndef main(inputs):\n    return {'env': dict(os.environ)}")
        finally:
            del os.environ["MERCURY_SIDECAR_TOKEN_TEST"]
        self.assertNotIn("hunter2", json.dumps(r["outputs"]))

    def test_bad_requests(self):
        self.assertEqual(call(self.server, "POST", "/run", {"inputs": {}})[0], 400)
        self.assertEqual(call(self.server, "POST", "/run", {"code": 5})[0], 400)
        self.assertEqual(call(self.server, "GET", "/nope")[0], 404)

    @unittest.skipIf(ms.resource is None, "resource limits need a POSIX system")
    def test_memory_limit(self):
        server = start(MERCURY_SIDECAR_MEMORY_MB="256")
        try:
            r = self.run_code("def main(inputs):\n    x = bytearray(1 << 30)\n    return {'n': len(x)}", server=server)
            self.assertIsNone(r["outputs"])
            self.assertEqual(r["error"]["kind"], "error")
        finally:
            server.shutdown()
            server.server_close()


class TokenTest(unittest.TestCase):
    def test_token(self):
        server = start(MERCURY_SIDECAR_TOKEN="s3cret")
        try:
            body = {"code": "def main(i):\n    return {'ok': True}"}
            self.assertEqual(call(server, "POST", "/run", body)[0], 401)
            self.assertEqual(call(server, "POST", "/run", body, token="wrong")[0], 401)
            status, out = call(server, "POST", "/run", body, token="s3cret")
            self.assertEqual((status, out["outputs"]), (200, {"ok": True}))
            # A bare health check works for probes but does not list packages.
            status, health = call(server, "GET", "/health")
            self.assertEqual(status, 200)
            self.assertNotIn("packages", health)
            self.assertIn("packages", call(server, "GET", "/health", token="s3cret")[1])
        finally:
            server.shutdown()
            server.server_close()


class BusyTest(unittest.TestCase):
    def test_too_many_jobs(self):
        server = start(MERCURY_SIDECAR_MAX_JOBS="1")
        try:
            slow = {"code": "import time\ndef main(i):\n    time.sleep(1.5)\n    return {}", "timeout_ms": 5000}
            t = threading.Thread(target=call, args=(server, "POST", "/run", slow))
            t.start()
            import time
            for _ in range(50):  # wait until the first job holds the slot
                if not server.slots.acquire(blocking=False):
                    break
                server.slots.release()
                time.sleep(0.05)
            status, body = call(server, "POST", "/run", {"code": "def main(i):\n    return {}"})
            self.assertEqual(status, 429, body)
            t.join()
        finally:
            server.shutdown()
            server.server_close()


class LimitsTest(unittest.TestCase):
    def test_big_request_is_refused(self):
        server = start()
        try:
            status, _ = call(server, "POST", "/run", {"code": "x" * (ms.MAX_BODY + 10)})
            self.assertEqual(status, 413)
        except (urllib.error.URLError, ConnectionError, OSError):
            pass  # the server closed the connection before the client finished sending: also a refusal
        finally:
            server.shutdown()
            server.server_close()


if __name__ == "__main__":
    unittest.main()
