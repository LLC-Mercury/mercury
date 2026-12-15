import { test } from "node:test";
import assert from "node:assert/strict";
import { SSEParser, readSSE } from "../dist/index.js";

function parseAll(chunks) {
  const p = new SSEParser();
  const out = [];
  for (const c of chunks) out.push(...p.push(c));
  p.end();
  return out.map((m) => ({ event: m.event, data: m.data }));
}

const sample =
  ": ping\n\n" +
  "event: start\ndata: {\"a\":1}\n\n" +
  "event: message\ndata: line one\ndata: line two\n\n" +
  "data:no-space\n\n" +
  "event: end\ndata\n\n";

const expected = [
  { event: "start", data: '{"a":1}' },
  { event: "message", data: "line one\nline two" },
  { event: "message", data: "no-space" },
  { event: "end", data: "" },
];

test("parses LF streams in one chunk", () => {
  assert.deepEqual(parseAll([sample]), expected);
});

test("parses CRLF and lone CR line endings", () => {
  assert.deepEqual(parseAll([sample.replace(/\n/g, "\r\n")]), expected);
  assert.deepEqual(parseAll([sample.replace(/\n/g, "\r")]), expected);
});

test("survives every possible chunk boundary", () => {
  for (const s of [sample, sample.replace(/\n/g, "\r\n"), sample.replace(/\n/g, "\r")]) {
    for (let i = 0; i <= s.length; i++) {
      assert.deepEqual(parseAll([s.slice(0, i), s.slice(i)]), expected, `split at ${i}`);
    }
    assert.deepEqual(parseAll([...s]), expected, "one character per chunk");
  }
});

test("ignores comments, unknown fields and a BOM; keeps id and retry", () => {
  const p = new SSEParser();
  const got = p.push("\ufeffid: 7\nretry: 1500\nfoo: bar\n: comment\nevent: x\ndata: 1\n\n");
  assert.equal(got.length, 1);
  assert.deepEqual(got[0], { event: "x", data: "1", id: "7", retry: 1500 });
});

test("drops an event without its blank line at the end", () => {
  assert.deepEqual(parseAll(["event: a\ndata: 1\n\nevent: b\ndata: 2\n"]), [{ event: "a", data: "1" }]);
});

test("an event with no data lines is not dispatched", () => {
  assert.deepEqual(parseAll(["event: lonely\n\n"]), []);
});

test("readSSE decodes UTF-8 split across chunks", async () => {
  const bytes = new TextEncoder().encode("event: message\ndata: {\"delta\":\"Привет 👋\"}\n\n");
  const body = new ReadableStream({
    start(c) {
      for (const b of bytes) c.enqueue(new Uint8Array([b]));
      c.close();
    },
  });
  const out = [];
  for await (const m of readSSE(body)) out.push(m);
  assert.equal(out.length, 1);
  assert.equal(JSON.parse(out[0].data).delta, "Привет 👋");
});
