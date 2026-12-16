import { test } from "node:test";
import assert from "node:assert/strict";
import { buildGroups, clipText, envGroup, fileInfo, formatBytes, orderNodes, parseEdited, setOverride, SECRET_MASK } from "./varModel.ts";

const node = (id: string, type = "template", extra: Record<string, unknown> = {}) => ({ id, type, title: id.toUpperCase(), position: { x: 0, y: 0 }, data: {}, ...extra });
const edge = (source: string, target: string) => ({ id: `${source}-${target}`, source, target });
const nr = (node_id: string, status: string, outputs?: Record<string, unknown>, extra: Record<string, unknown> = {}) =>
  ({ id: `r-${node_id}-${Math.random()}`, node_id, node_type: "template", title: node_id, status, attempt: 1, outputs, started_at: "", ms: 1, seq: 1, ...extra }) as never;

test("orderNodes follows the data, not the drawing order", () => {
  const g = { nodes: [node("c"), node("a", "start"), node("b")], edges: [edge("a", "b"), edge("b", "c")] };
  assert.deepEqual(orderNodes(g).map((n) => n.id), ["a", "b", "c"]);
  // A cycle does not lose steps.
  const cyc = { nodes: [node("a"), node("b")], edges: [edge("a", "b"), edge("b", "a")] };
  assert.deepEqual(orderNodes(cyc).map((n) => n.id), ["a", "b"]);
  // Steps of a loop come right after it.
  const loop = { nodes: [node("l", "loop"), node("in", "template", { parent: "l" }), node("z")], edges: [edge("l", "z")] };
  assert.deepEqual(orderNodes(loop).map((n) => n.id), ["l", "in", "z"]);
});

test("buildGroups lists start inputs, steps in graph order, env and sys", () => {
  const graph = {
    nodes: [node("end", "end"), node("start", "start"), node("tpl")],
    edges: [edge("start", "tpl"), edge("tpl", "end")],
    env: [
      { name: "URL", type: "string" as const, value: "http://x" },
      { name: "N", type: "number" as const, value: "42" },
      { name: "KEY", type: "secret" as const, value: "", has_value: true },
    ],
  };
  const groups = buildGroups({
    flowId: "f1",
    graph,
    nodes: [nr("start", "succeeded", {}), nr("tpl", "succeeded", { text: "hi" }), nr("tpl", "succeeded", { text: "second" })],
    run: { id: "run1", inputs: { name: "ann" }, query: "q", created_at: "t" },
  });
  assert.deepEqual(groups.map((g) => g.id), ["start", "tpl", "env", "sys"]);
  assert.deepEqual(groups[0].values, { name: "ann" });
  assert.equal(groups[1].passes, 2);
  assert.deepEqual(groups[1].values, { text: "second" });
  assert.deepEqual(groups[2].values, { URL: "http://x", N: 42, KEY: SECRET_MASK });
  assert.equal(groups[2].kinds?.KEY, "secret");
  assert.deepEqual(groups[3].values, { run_id: "run1", flow_id: "f1", query: "q", now: "t" });
});

test("a secret never shows its value, even if one slipped in", () => {
  const e = envGroup([{ name: "K", type: "secret", value: "hunter2-secret" }, { name: "E", type: "secret", value: "" }]);
  assert.equal(e.values.K, SECRET_MASK);
  assert.equal(e.values.E, "");
});

test("a running step has a group before it has outputs; a failed one without outputs has none", () => {
  const graph = { nodes: [node("a"), node("b")], edges: [edge("a", "b")] };
  const g = buildGroups({ flowId: "f", graph, nodes: [nr("a", "succeeded", { x: 1 }), nr("b", "running")] });
  assert.equal(g.find((x) => x.id === "b")?.running, true);
  const failed = buildGroups({ flowId: "f", graph, nodes: [nr("a", "failed")] });
  assert.equal(failed.find((x) => x.id === "a"), undefined);
});

test("a big output shows its preview and points at the stored record", () => {
  const graph = { nodes: [node("a")], edges: [] };
  const rec = nr("a", "succeeded", { _truncated: true, _size: 5000000, _preview: "abc" }, { id: "rec-1" });
  const g = buildGroups({ flowId: "f", graph, nodes: [rec] })[0];
  assert.deepEqual(g.values, { preview: "abc" });
  assert.equal(g.cutRunId, "rec-1");
  assert.equal(g.cutSize, 5000000);
});

test("edited values replace the run's in the group and are listed, env is never edited", () => {
  const graph = { nodes: [node("a")], edges: [], env: [{ name: "U", type: "string" as const, value: "u" }] };
  let o = setOverride({}, "a", "text", "mine");
  o = setOverride(o, "env", "U", "hack");
  const groups = buildGroups({ flowId: "f", graph, nodes: [nr("a", "succeeded", { text: "run", other: 1 })], overrides: o });
  assert.deepEqual(groups[0].values, { text: "mine", other: 1 });
  assert.deepEqual(groups[0].edited, ["text"]);
  assert.equal(groups.find((g) => g.id === "env")?.values.U, "u");
  assert.deepEqual(setOverride(o, "a", "text", undefined).a, undefined);
});

test("parseEdited reads JSON, else keeps the text", () => {
  assert.equal(parseEdited("42"), 42);
  assert.deepEqual(parseEdited('{"a": [1]}'), { a: [1] });
  assert.equal(parseEdited("hello there"), "hello there");
  assert.equal(parseEdited(""), "");
});

test("fileInfo, formatBytes and clipText", () => {
  assert.deepEqual(fileInfo({ name: "a.pdf", size: 2048, mime_type: "application/pdf" }), { name: "a.pdf", size: 2048, type: "application/pdf" });
  assert.equal(fileInfo({ name: "x", size: 3 }), null);
  assert.equal(fileInfo("a.pdf"), null);
  assert.equal(formatBytes(512), "512 B");
  assert.equal(formatBytes(2048), "2.0 KB");
  assert.equal(formatBytes(3 << 20), "3.0 MB");
  assert.deepEqual(clipText("short"), { text: "short", cut: false });
  const c = clipText("x".repeat(300));
  assert.equal(c.cut, true);
  assert.equal(c.text.length, 141);
  assert.equal(clipText("a\nb").cut, true);
});
