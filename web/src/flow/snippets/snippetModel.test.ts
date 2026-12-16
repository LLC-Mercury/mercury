import assert from "node:assert/strict";
import { test } from "node:test";
import { extractFragment, fragmentInputs, instantiate, rewriteRefs, splitPath } from "./snippetModel.ts";
import type { FlowGraph, FlowNode } from "../../api.ts";

const node = (id: string, type: string, data: Record<string, unknown>, x = 0, y = 0, parent?: string): FlowNode => ({
  id,
  type,
  title: id,
  position: { x, y },
  data,
  ...(parent ? { parent } : {}),
});

const graph = (): FlowGraph => ({
  nodes: [
    node("start", "start", { inputs: [] }),
    node("ask", "llm", { prompt: "{{start.query}} and {{ sys.user }}" }, 300, 100),
    node("fmt", "template", { template: "{{ask.text}} / {{ask.data.name | upper}} / {{other.value[0]}}" }, 600, 140),
    node("tail", "end", { outputs: [{ name: "r", value: "{{fmt.text}}" }] }, 900, 100),
  ],
  edges: [
    { id: "a", source: "start", target: "ask" },
    { id: "b", source: "ask", target: "fmt" },
    { id: "c", source: "fmt", target: "tail" },
  ],
  notes: [],
});

test("splits a path into its first segment and the rest", () => {
  assert.deepEqual(splitPath(".text"), { first: "text", rest: "" });
  assert.deepEqual(splitPath(".data.name"), { first: "data", rest: ".name" });
  assert.deepEqual(splitPath(".items[0].x"), { first: "items", rest: "[0].x" });
});

test("rewrites references and keeps spacing, paths and filters", () => {
  const out = rewriteRefs("{{ a.b.c | upper }} {{a.b}} {{z.q}}", (n, o) => (n === "a" ? `x.${o}2` : null));
  assert.equal(out, "{{ x.b2.c | upper }} {{x.b2}} {{z.q}}");
});

test("extracts a selection: only inner edges, never the Start step", () => {
  const f = extractFragment(graph(), ["start", "ask", "fmt"]);
  assert.deepEqual(f.nodes.map((n) => n.id), ["ask", "fmt"]);
  assert.deepEqual(f.edges.map((e) => e.id), ["b"]);
});

test("a loop brings its contents; a step leaving its loop gets a canvas position", () => {
  const g = graph();
  g.nodes.push(node("each", "loop", { items: "{{start.list}}" }, 100, 200), node("in", "variables", {}, 20, 30, "each"));
  const withLoop = extractFragment(g, ["each"]);
  assert.deepEqual(withLoop.nodes.map((n) => n.id), ["each", "in"]);
  assert.equal(withLoop.nodes[1].parent, "each");
  const alone = extractFragment(g, ["in"]);
  assert.equal(alone.nodes[0].parent, undefined);
  assert.deepEqual(alone.nodes[0].position, { x: 120, y: 230 });
});

test("finds the inputs: references to steps outside, not sys, not inner steps", () => {
  const f = extractFragment(graph(), ["ask", "fmt"]);
  assert.deepEqual(fragmentInputs(f.nodes).map((i) => i.ref), ["start.query", "other.value"]);
});

test("instantiates with fresh ids, remapped references and mapped inputs", () => {
  const f = extractFragment(graph(), ["ask", "fmt"]);
  const target = graph(); // already has ask and fmt
  const inst = instantiate({ ...f, inputs: fragmentInputs(f.nodes) }, target, {
    origin: { x: 1000, y: 500 },
    mapping: { "start.query": "start.question" },
  });
  assert.deepEqual(inst.idMap, { ask: "ask2", fmt: "fmt2" });
  const [ask, fmt] = inst.nodes;
  assert.equal(ask.data.prompt, "{{start.question}} and {{ sys.user }}");
  assert.equal(fmt.data.template, "{{ask2.text}} / {{ask2.data.name | upper}} / {{other.value[0]}}");
  assert.deepEqual(inst.edges.map((e) => [e.source, e.target]), [["ask2", "fmt2"]]);
  assert.deepEqual(inst.heads, ["ask2"]);
  assert.deepEqual(inst.unmapped, ["other.value"]);
  // The layout is kept, anchored at the origin.
  assert.deepEqual(ask.position, { x: 1000, y: 500 });
  assert.deepEqual(fmt.position, { x: 1300, y: 540 });
  // The source snippet is not touched.
  assert.equal(f.nodes[0].id, "ask");
});

test("keeps the old ids when they are free, and does not take a name an unmapped reference uses", () => {
  const f = extractFragment(graph(), ["fmt"]);
  const g: FlowGraph = { nodes: [node("start", "start", {})], edges: [], notes: [] };
  const inputs = fragmentInputs(f.nodes);
  assert.equal(instantiate({ ...f, inputs }, g, { origin: { x: 0, y: 0 } }).idMap.fmt, "fmt");
  // "ask" is the outside step fmt reads; with the input unmapped no new step may be called "ask".
  const clash = { nodes: [node("ask", "template", { template: "{{fmt.text}}" })], edges: [], inputs: [{ ref: "fmt.text", label: "" }] };
  assert.equal(instantiate(clash, g, { origin: { x: 0, y: 0 } }).idMap.ask, "ask");
  const self = { nodes: [node("fmt", "template", {})], edges: [], inputs: [{ ref: "fmt.text", label: "" }] };
  assert.equal(instantiate(self, g, { origin: { x: 0, y: 0 } }).idMap.fmt, "fmt2");
});

test("inserting the same snippet twice gives distinct ids", () => {
  const f = extractFragment(graph(), ["ask", "fmt"]);
  const s = { ...f, inputs: [] };
  let g: FlowGraph = { nodes: [], edges: [], notes: [] };
  for (let i = 0; i < 3; i++) {
    const inst = instantiate(s, g, { origin: { x: 0, y: 0 } });
    g = { ...g, nodes: [...g.nodes, ...inst.nodes], edges: [...g.edges, ...inst.edges] };
  }
  const ids = g.nodes.map((n) => n.id);
  assert.equal(new Set(ids).size, ids.length);
  assert.deepEqual(ids, ["ask", "fmt", "ask2", "fmt2", "ask3", "fmt3"]);
  assert.equal(g.nodes[5].data.template, "{{ask3.text}} / {{ask3.data.name | upper}} / {{other.value[0]}}");
});
