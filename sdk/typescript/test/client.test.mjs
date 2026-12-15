import { test, before, after } from "node:test";
import assert from "node:assert/strict";
import http from "node:http";
import { Mercury, MercuryError } from "../dist/index.js";

// A mock of the Mercury Service API. Each test sets `handler`.
let handler = null;
let server;
let baseUrl;
const seen = [];

before(async () => {
  server = http.createServer((req, res) => {
    let raw = "";
    req.on("data", (c) => (raw += c));
    req.on("end", () => {
      const rec = {
        method: req.method,
        url: req.url,
        auth: req.headers.authorization,
        accept: req.headers.accept,
        body: raw ? JSON.parse(raw) : undefined,
      };
      seen.push(rec);
      handler(rec, res, req);
    });
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  baseUrl = `http://127.0.0.1:${server.address().port}/`;
});

after(() => {
  server.closeAllConnections?.();
  server.close();
});

function json(res, status, body, headers = {}) {
  res.writeHead(status, { "Content-Type": "application/json; charset=utf-8", ...headers });
  res.end(JSON.stringify(body));
}

function sse(res) {
  res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-store" });
  return (event, data) => res.write(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`);
}

const chatResult = {
  conversation_id: "c1",
  message_id: "m1",
  status: "done",
  answer: "Hello",
  usage: { input_tokens: 4, output_tokens: 2 },
  cost: null,
  latency_ms: 12,
};

function client(key = "mk-test") {
  return new Mercury({ baseUrl, apiKey: key });
}

test("assistant.chat sends exactly the server's fields and returns the answer", async () => {
  seen.length = 0;
  handler = (req, res) => json(res, 200, chatResult);
  const r = await client().assistant.chat({ query: "hi", user: "u1", conversationId: "c1", inputs: { name: "Ann" } });
  assert.equal(r.answer, "Hello");
  assert.equal(r.usage.output_tokens, 2);
  const req = seen[0];
  assert.equal(req.method, "POST");
  assert.equal(req.url, "/api/v1/service/chat");
  assert.equal(req.auth, "Bearer mk-test");
  assert.deepEqual(req.body, { query: "hi", user: "u1", conversation_id: "c1", inputs: { name: "Ann" }, stream: false });
});

test("assistant.chat omits unset optional fields", async () => {
  seen.length = 0;
  handler = (req, res) => json(res, 200, chatResult);
  await client().assistant.chat({ query: "hi", user: "u1" });
  assert.deepEqual(seen[0].body, { query: "hi", user: "u1", stream: false });
});

test("assistant.stream yields typed events and final() joins the answer", async () => {
  seen.length = 0;
  handler = (req, res) => {
    // CRLF line endings, a ping comment and an event the SDK does not know.
    res.writeHead(200, { "Content-Type": "text/event-stream" });
    res.write(": ping\r\n\r\n");
    res.write('event: start\r\ndata: {"conversation_id":"c9","message_id":"m9"}\r\n\r\n');
    res.write('event: message\r\ndata: {"delta":"Hel"}\r\n\r\n');
    res.write('event: future_thing\r\ndata: {}\r\n\r\n');
    res.write('event: message\r\ndata: {"delta":"lo"}\r\n\r\n');
    res.end(`event: message_end\r\ndata: ${JSON.stringify({ ...chatResult, answer: undefined, conversation_id: "c9" })}\r\n\r\n`);
  };
  const s = await client().assistant.stream({ query: "hi", user: "u1" });
  assert.equal(seen[0].body.stream, true);
  assert.equal(seen[0].accept, "text/event-stream");
  const types = [];
  let text = "";
  for await (const ev of s) {
    types.push(ev.type);
    if (ev.type === "delta") text += ev.text;
    if (ev.type === "end") assert.equal(ev.result.status, "done");
  }
  assert.deepEqual(types, ["start", "delta", "delta", "end"]);
  assert.equal(text, "Hello");
  assert.equal(s.conversationId, "c9");
  assert.equal(s.messageId, "m9");

  const s2 = await client().assistant.stream({ query: "hi", user: "u1" });
  const final = await s2.final();
  assert.equal(final.answer, "Hello");
  assert.equal(final.conversation_id, "c9");
});

test("a thought step resets the answer text in final()", async () => {
  handler = (req, res) => {
    const send = sse(res);
    send("start", { conversation_id: "c", message_id: "m" });
    send("message", { delta: "Let me look." });
    send("step", { id: "s1", kind: "thought", text: "Let me look." });
    send("step", { id: "s2", kind: "tool", tool: "search", status: "running" });
    send("step", { id: "s2", kind: "tool", tool: "search", status: "done", output: "42" });
    send("message", { delta: "It is 42." });
    send("message_end", { ...chatResult, answer: undefined });
    res.end();
  };
  const s = await client().assistant.stream({ query: "q", user: "u" });
  const r = await s.final();
  assert.equal(r.answer, "It is 42.");
});

test("errors before the stream starts are typed MercuryErrors", async () => {
  handler = (req, res) =>
    json(res, 422, { error: { code: "validation", message: "name the end user (1-200 characters)", field: "user", reason: "required" } });
  await assert.rejects(
    () => client().assistant.stream({ query: "hi", user: "" }),
    (e) => e instanceof MercuryError && e.status === 422 && e.code === "validation" && e.field === "user" && e.reason === "required",
  );
});

test("401 for a bad key", async () => {
  handler = (req, res) =>
    json(res, 401, { error: { code: "invalid_api_key", message: "the API key is invalid or revoked" } });
  await assert.rejects(
    () => client("mk-nope").assistant.info(),
    (e) => e instanceof MercuryError && e.status === 401 && e.code === "invalid_api_key" && e.retryAfter === undefined,
  );
});

test("429 exposes retryAfter and nothing is retried", async () => {
  seen.length = 0;
  handler = (req, res) =>
    json(res, 429, { error: { code: "rate_limited", message: "too many requests" } }, { "Retry-After": "60" });
  await assert.rejects(
    () => client().assistant.chat({ query: "hi", user: "u" }),
    (e) => e instanceof MercuryError && e.status === 429 && e.code === "rate_limited" && e.retryAfter === 60,
  );
  assert.equal(seen.length, 1);
});

test("a non-JSON error page still gives a MercuryError", async () => {
  handler = (req, res) => {
    res.writeHead(502, { "Content-Type": "text/html" });
    res.end("<html>Bad gateway</html>");
  };
  await assert.rejects(
    () => client().assistant.info(),
    (e) => e instanceof MercuryError && e.status === 502 && e.code === "http_502",
  );
});

test("an error event mid-stream is yielded and final() throws it", async () => {
  handler = (req, res) => {
    const send = sse(res);
    send("start", { conversation_id: "c", message_id: "m" });
    send("message", { delta: "par" });
    send("error", { code: "provider_unavailable", message: "upstream died" });
    send("message_end", { ...chatResult, status: "error", answer: undefined });
    res.end();
  };
  const s = await client().assistant.stream({ query: "q", user: "u" });
  const types = [];
  for await (const ev of s) types.push(ev.type);
  assert.deepEqual(types, ["start", "delta", "error", "end"]);

  const s2 = await client().assistant.stream({ query: "q", user: "u" });
  await assert.rejects(() => s2.final(), (e) => e instanceof MercuryError && e.code === "provider_unavailable");
});

test("a stream cut before its final event throws stream_interrupted", async () => {
  handler = (req, res) => {
    const send = sse(res);
    send("start", { conversation_id: "c", message_id: "m" });
    res.end();
  };
  const s = await client().assistant.stream({ query: "q", user: "u" });
  await assert.rejects(
    async () => {
      for await (const _ of s) {
        // drain
      }
    },
    (e) => e instanceof MercuryError && e.code === "stream_interrupted" && e.status === 0,
  );
});

test("abort() ends the iteration quietly and closes the connection", async () => {
  let closed;
  const closedP = new Promise((r) => (closed = r));
  handler = (req, res, raw) => {
    const send = sse(res);
    send("start", { conversation_id: "c", message_id: "m" });
    send("message", { delta: "a" });
    raw.socket.on("close", () => closed());
    // never ends by itself
  };
  const s = await client().assistant.stream({ query: "q", user: "u" });
  const types = [];
  for await (const ev of s) {
    types.push(ev.type);
    if (ev.type === "delta") s.abort();
  }
  assert.deepEqual(types, ["start", "delta"]);
  assert.ok(s.signal.aborted);
  await closedP;
});

test("the caller's AbortSignal stops a stream too", async () => {
  handler = (req, res) => {
    const send = sse(res);
    send("start", { conversation_id: "c", message_id: "m" });
  };
  const ac = new AbortController();
  const s = await client().assistant.stream({ query: "q", user: "u", signal: ac.signal });
  const types = [];
  for await (const ev of s) {
    types.push(ev.type);
    ac.abort();
  }
  assert.deepEqual(types, ["start"]);
});

test("breaking out of the loop closes the connection", async () => {
  let closed;
  const closedP = new Promise((r) => (closed = r));
  handler = (req, res, raw) => {
    const send = sse(res);
    send("start", { conversation_id: "c", message_id: "m" });
    raw.socket.on("close", () => closed());
  };
  const s = await client().assistant.stream({ query: "q", user: "u" });
  for await (const ev of s) {
    assert.equal(ev.type, "start");
    break;
  }
  await closedP;
});

test("conversations, messages and deleteConversation send the user", async () => {
  seen.length = 0;
  handler = (req, res) => {
    if (req.method === "DELETE") {
      res.writeHead(204);
      res.end();
      return;
    }
    json(res, 200, { data: [{ id: "x" }] });
  };
  const a = client().assistant;
  assert.deepEqual(await a.conversations({ user: "u 1" }), [{ id: "x" }]);
  assert.deepEqual(await a.messages({ user: "u 1", conversationId: "c/1" }), [{ id: "x" }]);
  assert.equal(await a.deleteConversation({ user: "u 1", conversationId: "c1" }), undefined);
  assert.deepEqual(
    seen.map((r) => `${r.method} ${r.url}`),
    [
      "GET /api/v1/service/conversations?user=u+1",
      "GET /api/v1/service/conversations/c%2F1/messages?user=u+1",
      "DELETE /api/v1/service/conversations/c1?user=u+1",
    ],
  );
});

test("flows.run blocking", async () => {
  seen.length = 0;
  handler = (req, res) =>
    json(res, 200, { run_id: "r1", status: "succeeded", outputs: { result: "ok" }, usage: { input_tokens: 0, output_tokens: 0 }, steps: 2, elapsed_ms: 3 });
  const r = await client("mf-k").flows.run({ inputs: { text: "hi", n: 2 } });
  assert.equal(r.outputs.result, "ok");
  assert.equal(seen[0].url, "/api/v1/service/flows/run");
  assert.equal(seen[0].auth, "Bearer mf-k");
  assert.deepEqual(seen[0].body, { inputs: { text: "hi", n: 2 }, stream: false });
});

test("flows.stream yields start, node, delta, done; stop() calls the server", async () => {
  seen.length = 0;
  handler = (req, res) => {
    if (req.url.endsWith("/stop")) {
      res.writeHead(204);
      res.end();
      return;
    }
    const send = sse(res);
    send("start", { run_id: "r7", conversation_id: "c7" });
    send("node", { id: "n1", node_id: "start", node_type: "start", title: "Start", status: "running", attempt: 1, started_at: "", ms: 0, seq: 1 });
    send("node", { id: "n1", node_id: "start", node_type: "start", title: "Start", status: "succeeded", attempt: 1, started_at: "", ms: 1, seq: 2 });
    send("message", { delta: "Hi" });
    send("done", { run_id: "r7", conversation_id: "c7", status: "succeeded", outputs: {}, answer: "Hi", usage: { input_tokens: 1, output_tokens: 1 }, steps: 3, elapsed_ms: 5 });
    res.end();
  };
  const s = await client("mf-k").flows.stream({ query: "hello", user: "u", conversationId: "c7" });
  assert.deepEqual(seen[0].body, { query: "hello", conversation_id: "c7", user: "u", stream: true });
  const types = [];
  for await (const ev of s) {
    types.push(ev.type === "node" ? `node:${ev.node.status}` : ev.type);
    if (ev.type === "start") await s.stop();
  }
  assert.deepEqual(types, ["start", "node:running", "node:succeeded", "delta", "done"]);
  assert.equal(s.runId, "r7");
  assert.equal(s.conversationId, "c7");
  assert.equal(seen[1].method, "POST");
  assert.equal(seen[1].url, "/api/v1/service/flows/runs/r7/stop");
});

test("flows.stop of a finished run is a 404 MercuryError", async () => {
  handler = (req, res) => json(res, 404, { error: { code: "not_found", message: "not found" } });
  await assert.rejects(
    () => client("mf-k").flows.stop("gone"),
    (e) => e instanceof MercuryError && e.status === 404 && e.code === "not_found",
  );
});

test("a flow error event ends the stream and final() throws", async () => {
  handler = (req, res) => {
    const send = sse(res);
    send("start", { run_id: "r", conversation_id: "" });
    send("error", { code: "internal", message: "internal error" });
    res.end();
  };
  const s = await client("mf-k").flows.stream({ inputs: {} });
  await assert.rejects(() => s.final(), (e) => e instanceof MercuryError && e.code === "internal");
});

test("network failures are MercuryError network_error", async () => {
  const m = new Mercury({ baseUrl: "http://127.0.0.1:1", apiKey: "mk-x" });
  await assert.rejects(() => m.assistant.info(), (e) => e instanceof MercuryError && e.status === 0 && e.code === "network_error");
});

test("a custom fetch is used", async () => {
  const calls = [];
  const m = new Mercury({
    baseUrl: "https://example.invalid",
    apiKey: "mk-x",
    fetch: async (url, init) => {
      calls.push([url, init.method]);
      return new Response(JSON.stringify({ name: "A", greeting: "", variables: [] }), { status: 200 });
    },
  });
  const info = await m.assistant.info();
  assert.equal(info.name, "A");
  assert.deepEqual(calls, [["https://example.invalid/api/v1/service/app", "GET"]]);
});
