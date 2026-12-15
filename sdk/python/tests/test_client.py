import json
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from mercury_sdk import Mercury, MercuryError

CHAT_RESULT = {
    "conversation_id": "c1",
    "message_id": "m1",
    "status": "done",
    "answer": "Hello",
    "usage": {"input_tokens": 4, "output_tokens": 2},
    "cost": None,
    "latency_ms": 12,
}


class Mock:
    """What the test server does; each test sets ``handler``."""

    handler = None
    seen = []
    closed = threading.Event()


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def _any(self):
        n = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(n) if n else b""
        Mock.seen.append({
            "method": self.command,
            "path": self.path,
            "auth": self.headers.get("Authorization"),
            "accept": self.headers.get("Accept"),
            "body": json.loads(raw) if raw else None,
        })
        Mock.handler(self)

    do_GET = do_POST = do_DELETE = _any

    # helpers
    def json(self, status, body, headers=None):
        raw = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(raw)))
        for k, v in (headers or {}).items():
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(raw)

    def no_content(self):
        self.send_response(204)
        self.end_headers()

    def sse_start(self):
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Transfer-Encoding", "chunked")
        self.send_header("Connection", "close")
        self.end_headers()

    def raw(self, text):
        b = text.encode("utf-8")
        self.wfile.write(f"{len(b):x}\r\n".encode() + b + b"\r\n")
        self.wfile.flush()

    def send(self, event, data):
        self.raw(f"event: {event}\ndata: {json.dumps(data)}\n\n")

    def finish_chunks(self):
        self.wfile.write(b"0\r\n\r\n")
        self.wfile.flush()
        self.close_connection = True


class ClientTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        cls.server.daemon_threads = True
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()
        cls.base = f"http://127.0.0.1:{cls.server.server_address[1]}/"

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()

    def setUp(self):
        Mock.seen = []
        Mock.closed = threading.Event()

    def client(self, key="mk-test"):
        return Mercury(self.base, key, timeout=10)

    def test_chat_sends_exact_fields(self):
        Mock.handler = lambda h: h.json(200, CHAT_RESULT)
        r = self.client().assistant.chat("hi", user="u1", conversation_id="c1", inputs={"name": "Ann"})
        self.assertEqual(r["answer"], "Hello")
        req = Mock.seen[0]
        self.assertEqual((req["method"], req["path"], req["auth"]), ("POST", "/api/v1/service/chat", "Bearer mk-test"))
        self.assertEqual(req["body"], {"query": "hi", "user": "u1", "conversation_id": "c1", "inputs": {"name": "Ann"}, "stream": False})

        self.client().assistant.chat("hi", user="u1")
        self.assertEqual(Mock.seen[1]["body"], {"query": "hi", "user": "u1", "stream": False})

    def test_stream_events_and_final(self):
        def h(h):
            h.sse_start()
            h.raw(": ping\r\n\r\n")
            h.raw('event: start\r\ndata: {"conversation_id":"c9","message_id":"m9"}\r\n\r\n')
            h.raw('event: message\r\ndata: {"delta":"Hel"}\r\n\r\nevent: future\r\ndata: {}\r\n\r\nevent: mess')
            h.raw('age\r\ndata: {"delta":"lo"}\r\n\r\n')
            end = dict(CHAT_RESULT, conversation_id="c9")
            del end["answer"]
            h.send("message_end", end)
            h.finish_chunks()

        Mock.handler = h
        with self.client().assistant.stream("hi", user="u1") as s:
            events = list(s)
        self.assertEqual(Mock.seen[0]["body"]["stream"], True)
        self.assertEqual(Mock.seen[0]["accept"], "text/event-stream")
        self.assertEqual([e["type"] for e in events], ["start", "delta", "delta", "end"])
        self.assertEqual("".join(e["text"] for e in events if e["type"] == "delta"), "Hello")
        self.assertEqual((s.conversation_id, s.message_id), ("c9", "m9"))

        r = self.client().assistant.stream("hi", user="u1").final()
        self.assertEqual((r["answer"], r["conversation_id"]), ("Hello", "c9"))

    def test_thought_resets_answer(self):
        def h(h):
            h.sse_start()
            h.send("start", {"conversation_id": "c", "message_id": "m"})
            h.send("message", {"delta": "Let me look."})
            h.send("step", {"id": "s1", "kind": "thought", "text": "Let me look."})
            h.send("step", {"id": "s2", "kind": "tool", "status": "done"})
            h.send("message", {"delta": "It is 42."})
            h.send("message_end", {"conversation_id": "c", "message_id": "m", "status": "done"})
            h.finish_chunks()

        Mock.handler = h
        self.assertEqual(self.client().assistant.stream("q", user="u").final()["answer"], "It is 42.")

    def test_validation_error_before_stream(self):
        Mock.handler = lambda h: h.json(422, {"error": {"code": "validation", "message": "name the end user", "field": "user", "reason": "required"}})
        with self.assertRaises(MercuryError) as cm:
            self.client().assistant.stream("hi", user="")
        e = cm.exception
        self.assertEqual((e.status, e.code, e.field, e.reason), (422, "validation", "user", "required"))

    def test_bad_key_401(self):
        Mock.handler = lambda h: h.json(401, {"error": {"code": "invalid_api_key", "message": "the API key is invalid or revoked"}})
        with self.assertRaises(MercuryError) as cm:
            self.client("mk-nope").assistant.info()
        self.assertEqual((cm.exception.status, cm.exception.code, cm.exception.retry_after), (401, "invalid_api_key", None))

    def test_rate_limit_429_retry_after(self):
        Mock.handler = lambda h: h.json(429, {"error": {"code": "rate_limited", "message": "too many"}}, {"Retry-After": "60"})
        with self.assertRaises(MercuryError) as cm:
            self.client().assistant.chat("hi", user="u")
        self.assertEqual((cm.exception.status, cm.exception.retry_after), (429, 60))
        self.assertEqual(len(Mock.seen), 1, "nothing is retried")

    def test_non_json_error(self):
        def h(h):
            raw = b"<html>Bad gateway</html>"
            h.send_response(502)
            h.send_header("Content-Length", str(len(raw)))
            h.end_headers()
            h.wfile.write(raw)

        Mock.handler = h
        with self.assertRaises(MercuryError) as cm:
            self.client().assistant.info()
        self.assertEqual((cm.exception.status, cm.exception.code), (502, "http_502"))

    def test_error_event_mid_stream(self):
        def h(h):
            h.sse_start()
            h.send("start", {"conversation_id": "c", "message_id": "m"})
            h.send("error", {"code": "provider_unavailable", "message": "upstream died"})
            h.send("message_end", {"conversation_id": "c", "message_id": "m", "status": "error"})
            h.finish_chunks()

        Mock.handler = h
        with self.client().assistant.stream("q", user="u") as s:
            self.assertEqual([e["type"] for e in s], ["start", "error", "end"])
        with self.assertRaises(MercuryError) as cm:
            self.client().assistant.stream("q", user="u").final()
        self.assertEqual(cm.exception.code, "provider_unavailable")

    def test_interrupted_stream(self):
        def h(h):
            h.sse_start()
            h.send("start", {"conversation_id": "c", "message_id": "m"})
            h.finish_chunks()

        Mock.handler = h
        with self.assertRaises(MercuryError) as cm:
            list(self.client().assistant.stream("q", user="u"))
        self.assertEqual((cm.exception.status, cm.exception.code), (0, "stream_interrupted"))

    def test_close_ends_quietly_and_disconnects(self):
        def h(h):
            h.sse_start()
            h.send("start", {"conversation_id": "c", "message_id": "m"})
            h.send("message", {"delta": "a"})
            # Keep writing pings until the client goes away.
            try:
                for _ in range(200):
                    if Mock.closed.wait(0.05):
                        break
                    h.raw(": ping\n\n")
            except OSError:
                Mock.closed.set()

        Mock.handler = h
        types = []
        s = self.client().assistant.stream("q", user="u")
        for ev in s:
            types.append(ev["type"])
            if ev["type"] == "delta":
                s.close()
        self.assertEqual(types, ["start", "delta"])
        self.assertTrue(s.closed)
        self.assertTrue(Mock.closed.wait(5), "the server should see the connection close")

    def test_conversation_endpoints(self):
        def h(h):
            if h.command == "DELETE":
                h.no_content()
            else:
                h.json(200, {"data": [{"id": "x"}]})

        Mock.handler = h
        a = self.client().assistant
        self.assertEqual(a.conversations(user="u 1"), [{"id": "x"}])
        self.assertEqual(a.messages("c/1", user="u 1"), [{"id": "x"}])
        self.assertIsNone(a.delete_conversation("c1", user="u 1"))
        self.assertEqual([f"{r['method']} {r['path']}" for r in Mock.seen], [
            "GET /api/v1/service/conversations?user=u+1",
            "GET /api/v1/service/conversations/c%2F1/messages?user=u+1",
            "DELETE /api/v1/service/conversations/c1?user=u+1",
        ])

    def test_flow_run_blocking(self):
        Mock.handler = lambda h: h.json(200, {"run_id": "r1", "status": "succeeded", "outputs": {"result": "ok"}, "steps": 2})
        r = self.client("mf-k").flows.run({"text": "hi", "n": 2})
        self.assertEqual(r["outputs"]["result"], "ok")
        self.assertEqual(Mock.seen[0]["path"], "/api/v1/service/flows/run")
        self.assertEqual(Mock.seen[0]["auth"], "Bearer mf-k")
        self.assertEqual(Mock.seen[0]["body"], {"inputs": {"text": "hi", "n": 2}, "stream": False})

    def test_flow_stream_and_stop(self):
        def h(h):
            if h.path.endswith("/stop"):
                h.no_content()
                return
            h.sse_start()
            h.send("start", {"run_id": "r7", "conversation_id": "c7"})
            h.send("node", {"id": "n1", "node_id": "start", "status": "running"})
            h.send("node", {"id": "n1", "node_id": "start", "status": "succeeded"})
            h.send("message", {"delta": "Hi"})
            h.send("done", {"run_id": "r7", "status": "succeeded", "outputs": {}})
            h.finish_chunks()

        Mock.handler = h
        c = self.client("mf-k")
        types = []
        with c.flows.stream(query="hello", user="u", conversation_id="c7") as s:
            for ev in s:
                types.append(f"node:{ev['node']['status']}" if ev["type"] == "node" else ev["type"])
                if ev["type"] == "start":
                    s.stop()
        self.assertEqual(Mock.seen[0]["body"], {"query": "hello", "conversation_id": "c7", "user": "u", "stream": True})
        self.assertEqual(types, ["start", "node:running", "node:succeeded", "delta", "done"])
        self.assertEqual((s.run_id, s.conversation_id), ("r7", "c7"))
        self.assertEqual((Mock.seen[1]["method"], Mock.seen[1]["path"]), ("POST", "/api/v1/service/flows/runs/r7/stop"))

    def test_flow_stop_404(self):
        Mock.handler = lambda h: h.json(404, {"error": {"code": "not_found", "message": "not found"}})
        with self.assertRaises(MercuryError) as cm:
            self.client("mf-k").flows.stop("gone")
        self.assertEqual((cm.exception.status, cm.exception.code), (404, "not_found"))

    def test_flow_error_event(self):
        def h(h):
            h.sse_start()
            h.send("start", {"run_id": "r", "conversation_id": ""})
            h.send("error", {"code": "internal", "message": "internal error"})
            h.finish_chunks()

        Mock.handler = h
        with self.assertRaises(MercuryError) as cm:
            self.client("mf-k").flows.stream({}).final()
        self.assertEqual(cm.exception.code, "internal")

    def test_network_error(self):
        with self.assertRaises(MercuryError) as cm:
            Mercury("http://127.0.0.1:1", "mk-x", timeout=5).assistant.info()
        self.assertEqual((cm.exception.status, cm.exception.code), (0, "network_error"))


if __name__ == "__main__":
    unittest.main()
