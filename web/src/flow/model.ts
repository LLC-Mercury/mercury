// The flow graph on the client: node kinds, what each one outputs, and graph helpers.
import type { FlowEdge, FlowGraph, FlowKind, FlowNode } from "../api";
import { systemVarsFor } from "./envModel";

export type Group = "io" | "ai" | "data" | "logic" | "net";
export type Out = { name: string; type: string };
export type Handle = { id: string; label?: string };

type Named = { name: string; value: string };
type Field = { name: string; type: string; description?: string; required?: boolean };

export const KINDS: { type: string; group: Group; chatOnly?: boolean; flowOnly?: boolean; needsPython?: boolean; data: () => Record<string, unknown> }[] = [
  { type: "start", group: "io", data: () => ({ inputs: [] }) },
  { type: "end", group: "io", flowOnly: true, data: () => ({ outputs: [{ name: "result", value: "" }] }) },
  { type: "answer", group: "io", chatOnly: true, data: () => ({ text: "" }) },
  {
    type: "llm",
    group: "ai",
    data: () => ({ credential_id: "", model: "", system: "", prompt: "", params: {}, memory: false, output: "text", fields: [] }),
  },
  { type: "classifier", group: "ai", data: () => ({ credential_id: "", model: "", input: "", instructions: "", classes: [{ id: "c1", name: "" }, { id: "c2", name: "" }] }) },
  { type: "extractor", group: "ai", data: () => ({ credential_id: "", model: "", input: "", instructions: "", fields: [{ name: "value", type: "string", required: true }] }) },
  { type: "agent", group: "ai", data: () => ({ credential_id: "", model: "", instructions: "", prompt: "", tools: [], max_steps: 5, params: {} }) },
  { type: "agent_app", group: "ai", data: () => ({ agent_id: "", input: "" }) },
  { type: "knowledge", group: "data", data: () => ({ libraries: [], query: "", top_k: 4, min_score: 0 }) },
  { type: "template", group: "data", data: () => ({ template: "", inputs: [] }) },
  { type: "code", group: "data", data: () => ({ code: "function main(input) {\n  return { result: input };\n}\n", inputs: [], outputs: [{ name: "result", type: "any" }], timeout_ms: 5000 }) },
  {
    type: "python",
    group: "data",
    needsPython: true,
    data: () => ({ code: "def main(inputs: dict) -> dict:\n    return {\"result\": inputs}\n", inputs: [], outputs: [{ name: "result", type: "any" }], timeout_ms: 5000 }),
  },
  { type: "variables", group: "data", data: () => ({ vars: [{ name: "value", value: "" }] }) },
  { type: "merge", group: "data", data: () => ({ sources: ["", ""] }) },
  { type: "list_op", group: "data", data: () => ({ items: "", ops: [{ kind: "filter", field: "", op: "not_empty", value: "" }] }) },
  { type: "doc_extract", group: "data", data: () => ({ source: "", filename: "", max_chars: 50000 }) },
  { type: "if_else", group: "logic", data: () => ({ cases: [{ id: "yes", logic: "and", conditions: [{ left: "", op: "equals", right: "" }] }] }) },
  { type: "loop", group: "logic", data: () => ({ items: "", output: "", parallel: false, concurrency: 4, on_item_error: "fail" }) },
  {
    type: "human",
    group: "logic",
    flowOnly: true,
    data: () => ({
      title: "Проверьте и подтвердите",
      message: "",
      fields: [{ name: "comment", label: "Комментарий", type: "paragraph", required: false }],
      submit_label: "",
      timeout_hours: 72,
      on_timeout: "fail",
      notify: { email: "", telegram_chat: "" },
    }),
  },
  { type: "http", group: "net", data: () => ({ method: "GET", url: "", headers: [], query: [], body_type: "none", body: "", form: [], timeout_s: 30 }) },
  { type: "tool", group: "net", data: () => ({ connector: "", tool: "", arguments: [] }) },
];

export const kindOf = (type: string) => KINDS.find((k) => k.type === type);

const arr = <T,>(v: unknown): T[] => (Array.isArray(v) ? (v as T[]) : []);
const str = (v: unknown) => (typeof v === "string" ? v : "");

/** The value type a form field gives: the start step's inputs and a human step's answers. */
const fieldType = (t: string) => (t === "number" ? "number" : t === "checkbox" ? "boolean" : t === "json" ? "any" : "string");

/** What a node publishes for later steps. */
export function outputsOf(n: FlowNode): Out[] {
  const d = n.data;
  let out: Out[];
  switch (n.type) {
    case "start":
      out = arr<{ name: string; type: string }>(d.inputs).map((f) => ({ name: f.name, type: fieldType(f.type) }));
      break;
    case "human":
      out = [
        ...arr<{ name: string; type: string }>(d.fields).map((f) => ({ name: f.name, type: fieldType(f.type) })),
        { name: "responded_by", type: "string" },
        { name: "responded_at", type: "string" },
        { name: "timed_out", type: "boolean" },
      ];
      break;
    case "end":
      out = arr<Named>(d.outputs).map((o) => ({ name: o.name, type: "any" }));
      break;
    case "answer":
    case "template":
      out = [{ name: "text", type: "string" }];
      break;
    case "llm":
      out = [{ name: "text", type: "string" }];
      if (d.output === "json") {
        out.push({ name: "data", type: "object" });
        for (const f of arr<Field>(d.fields)) out.push({ name: `data.${f.name}`, type: f.type });
      }
      break;
    case "knowledge":
      out = [
        { name: "text", type: "string" },
        { name: "passages", type: "array" },
      ];
      break;
    case "if_else":
      out = [{ name: "case", type: "string" }];
      break;
    case "code":
    case "python":
      out = arr<Out>(d.outputs);
      break;
    case "http":
      out = [
        { name: "status", type: "number" },
        { name: "body", type: "string" },
        { name: "json", type: "any" },
        { name: "headers", type: "object" },
      ];
      break;
    case "variables":
      out = arr<Named>(d.vars).map((v) => ({ name: v.name, type: "any" }));
      break;
    case "merge":
      out = [{ name: "value", type: "any" }];
      break;
    case "classifier":
      out = [
        { name: "class", type: "string" },
        { name: "class_id", type: "string" },
      ];
      break;
    case "extractor":
      out = arr<Field>(d.fields).map((f) => ({ name: f.name, type: f.type }));
      break;
    case "loop":
      out = [
        { name: "output", type: "array" },
        { name: "count", type: "number" },
      ];
      break;
    case "tool":
      out = [
        { name: "text", type: "string" },
        { name: "json", type: "any" },
      ];
      break;
    case "agent":
      out = [
        { name: "text", type: "string" },
        { name: "steps", type: "array" },
      ];
      break;
    case "agent_app":
      out = [
        { name: "text", type: "string" },
        { name: "steps", type: "array" },
        { name: "step_count", type: "number" },
      ];
      break;
    case "doc_extract":
      out = [
        { name: "text", type: "string" },
        { name: "truncated", type: "boolean" },
        { name: "chars", type: "number" },
        { name: "format", type: "string" },
        { name: "title", type: "string" },
        { name: "pages", type: "number" },
      ];
      break;
    case "list_op":
      out = [
        { name: "result", type: "array" },
        { name: "count", type: "number" },
        { name: "first", type: "any" },
        { name: "last", type: "any" },
      ];
      break;
    default:
      out = [];
  }
  out = out.filter((o) => o.name);
  if (n.on_error && n.on_error.strategy !== "fail") {
    out.push({ name: "error", type: "string" }, { name: "error_code", type: "string" });
  }
  return out;
}

/** The node's outgoing handles: "" is the plain one. */
export function handlesOf(n: FlowNode): Handle[] {
  let h: Handle[];
  switch (n.type) {
    case "end":
      h = [];
      break;
    case "if_else":
      h = [...arr<{ id: string }>(n.data.cases).map((c) => ({ id: c.id })), { id: "else" }];
      break;
    case "classifier":
      h = arr<{ id: string; name: string }>(n.data.classes).map((c) => ({ id: c.id, label: c.name || c.id }));
      break;
    case "human":
      h = n.data.on_timeout === "branch" ? [{ id: "" }, { id: "timeout" }] : [{ id: "" }];
      break;
    default:
      h = [{ id: "" }];
  }
  if (n.on_error?.strategy === "branch") h.push({ id: "error" });
  return h;
}

/** Steps whose results a node may use: those that always run before it. */
export function ancestors(g: FlowGraph, id: string): FlowNode[] {
  const byId = new Map(g.nodes.map((n) => [n.id, n]));
  const seen = new Set<string>();
  const stack = [id];
  const node = byId.get(id);
  // Inside a loop, the loop node and everything before it count too.
  if (node?.parent) stack.push(node.parent);
  if (node?.parent) seen.add(node.parent);
  while (stack.length) {
    const cur = stack.pop()!;
    for (const e of g.edges) {
      if (e.target === cur && !seen.has(e.source)) {
        seen.add(e.source);
        stack.push(e.source);
        const p = byId.get(e.source)?.parent;
        if (p && !seen.has(p)) {
          seen.add(p);
          stack.push(p);
        }
      }
    }
  }
  seen.delete(id);
  return g.nodes.filter((n) => seen.has(n.id));
}

export type Var = { ref: string; node: string; nodeTitle: string; field: string; type: string; hint?: string };

/** Every value a node can reference, grouped by the node it comes from. */
export function variablesFor(g: FlowGraph, kind: FlowKind, id: string, sysHints: Record<string, string>, loopHints: [string, string], env: { name: string; type: string }[] = []): Var[] {
  const out: Var[] = [];
  const self = g.nodes.find((n) => n.id === id);
  for (const a of ancestors(g, id)) {
    if (a.type === "loop" && self?.parent === a.id) {
      out.push({ ref: `${a.id}.item`, node: a.id, nodeTitle: a.title, field: "item", type: "any", hint: loopHints[0] });
      out.push({ ref: `${a.id}.index`, node: a.id, nodeTitle: a.title, field: "index", type: "number", hint: loopHints[1] });
      continue;
    }
    for (const o of outputsOf(a)) out.push({ ref: `${a.id}.${o.name}`, node: a.id, nodeTitle: a.title, field: o.name, type: o.type });
  }
  for (const s of systemVarsFor(kind)) out.push({ ref: `sys.${s.name}`, node: "sys", nodeTitle: "sys", field: s.name, type: s.type, hint: sysHints[s.name] });
  // The environment: fixed values of the flow. A secret is listed too, but its value is never shown.
  for (const v of env) out.push({ ref: `env.${v.name}`, node: "env", nodeTitle: "env", field: v.name, type: v.type === "number" ? "number" : "string", hint: v.type === "secret" ? "secret" : undefined });
  return out;
}

/** A short unique reference name for a new node, like llm, llm2. */
export function newNodeId(g: FlowGraph, type: string): string {
  const base = type === "if_else" ? "if" : type;
  const taken = new Set(g.nodes.map((n) => n.id));
  if (!taken.has(base)) return base;
  for (let i = 2; ; i++) if (!taken.has(`${base}${i}`)) return `${base}${i}`;
}

export const edgeId = (e: Omit<FlowEdge, "id">) => `${e.source}:${e.source_handle ?? ""}>${e.target}`;

export const NODE_W = 248;
export const LOOP_PAD = 28;

/** Lays nodes out left to right by their longest path from the start; loops get their insides laid out too. */
export function autoLayout(g: FlowGraph): FlowGraph {
  const nodes = g.nodes.map((n) => ({ ...n, position: { ...n.position } }));
  const byId = new Map(nodes.map((n) => [n.id, n]));
  const heightOf = (n: FlowNode) => (n.type === "loop" ? (n.size?.h ?? 240) : 96 + Math.max(0, handlesOf(n).length - 1) * 22);

  const layoutScope = (parent: string | undefined, origin: { x: number; y: number }) => {
    const members = nodes.filter((n) => (n.parent ?? "") === (parent ?? ""));
    if (!members.length) return { w: 0, h: 0 };
    // Inner loops first, so their sizes are known.
    for (const m of members) {
      if (m.type === "loop") {
        const size = layoutScope(m.id, { x: LOOP_PAD, y: LOOP_PAD + 36 });
        m.size = { w: Math.max(size.w + LOOP_PAD * 2, 320), h: Math.max(size.h + LOOP_PAD * 2 + 36, 200) };
      }
    }
    const ids = new Set(members.map((m) => m.id));
    const inner = g.edges.filter((e) => ids.has(e.source) && ids.has(e.target));
    const layer = new Map<string, number>();
    const indeg = new Map(members.map((m) => [m.id, 0]));
    for (const e of inner) indeg.set(e.target, (indeg.get(e.target) ?? 0) + 1);
    const queue = members.filter((m) => !indeg.get(m.id)).map((m) => m.id);
    for (const id of queue) layer.set(id, 0);
    while (queue.length) {
      const id = queue.shift()!;
      for (const e of inner.filter((x) => x.source === id)) {
        layer.set(e.target, Math.max(layer.get(e.target) ?? 0, (layer.get(id) ?? 0) + 1));
        indeg.set(e.target, (indeg.get(e.target) ?? 1) - 1);
        if (!indeg.get(e.target)) queue.push(e.target);
      }
    }
    const columns: FlowNode[][] = [];
    for (const m of members) {
      const l = layer.get(m.id) ?? 0;
      (columns[l] ??= []).push(m);
    }
    // Keep the existing vertical order within a column, so branches do not swap sides.
    let x = origin.x;
    let maxH = 0;
    for (const col of columns) {
      if (!col) continue;
      col.sort((a, b) => a.position.y - b.position.y);
      let y = origin.y;
      let colW = NODE_W;
      for (const m of col) {
        m.position = { x, y };
        const w = m.type === "loop" ? (m.size?.w ?? 320) : NODE_W;
        colW = Math.max(colW, w);
        y += heightOf(m) + 40;
      }
      maxH = Math.max(maxH, y - origin.y - 40);
      x += colW + 72;
    }
    return { w: x - origin.x - 72, h: maxH };
  };
  layoutScope(undefined, { x: 0, y: 0 });
  void byId;
  return { ...g, nodes };
}

/** Parents first: the canvas needs a loop before the steps inside it. */
export function sortForCanvas(nodes: FlowNode[]): FlowNode[] {
  return [...nodes].sort((a, b) => (a.parent ? 1 : 0) - (b.parent ? 1 : 0));
}

/** Words the human step's summary needs; the card passes them in its language. */
export type SummaryWords = { fields: (n: number) => string; hours: (n: number) => string };
const plainWords: SummaryWords = { fields: (k) => `${k} fields`, hours: (h) => `${h} h` };

/** A one-line description of what the node is set to do, for the card. */
export function summaryOf(n: FlowNode, words: SummaryWords = plainWords): string {
  const d = n.data;
  const clip = (s: string, k = 64) => (s.length > k ? s.slice(0, k - 1) + "…" : s);
  switch (n.type) {
    case "start":
      return arr<{ name: string }>(d.inputs)
        .map((f) => f.name)
        .join(", ");
    case "end":
      return arr<Named>(d.outputs)
        .map((o) => o.name)
        .join(", ");
    case "answer":
      return clip(str(d.text));
    case "llm":
    case "classifier":
    case "extractor":
    case "agent":
      return str(d.model);
    case "agent_app":
      return clip(str(d.input));
    case "knowledge":
      return clip(str(d.query));
    case "template":
      return clip(str(d.template));
    case "code":
    case "python":
      return arr<Out>(d.outputs)
        .map((o) => o.name)
        .join(", ");
    case "http":
      return clip(`${str(d.method)} ${str(d.url)}`);
    case "variables":
      return arr<Named>(d.vars)
        .map((v) => v.name)
        .join(", ");
    case "loop":
      return clip(str(d.items));
    case "tool":
      return str(d.tool);
    case "doc_extract":
      return clip(str(d.source));
    case "list_op":
      return clip(
        [str(d.items), ...arr<{ kind: string }>(d.ops).map((o) => o.kind)].filter(Boolean).join(" → "),
      );
    case "human": {
      const h = typeof d.timeout_hours === "number" && d.timeout_hours > 0 ? d.timeout_hours : 72;
      return [words.fields(arr(d.fields).length), words.hours(h), clip(str(d.title), 40)].filter(Boolean).join(" · ");
    }
  }
  return "";
}
