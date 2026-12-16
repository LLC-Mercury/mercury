// What the variable inspector shows: the values a test run left behind, grouped
// by the step that made them, in the order of the graph. No imports besides
// types, so the rules can be tested alone.

import type { FlowGraph, FlowNode, NodeRun } from "../api";

export type VarGroup = {
  /** Unique key of the group: a node id, "env" or "sys". */
  id: string;
  kind: "node" | "env" | "sys";
  /** The node that produced the values; set only for a node's group. */
  nodeId?: string;
  title: string;
  type: string;
  values: Record<string, unknown>;
  /** How the values are named in the type column when it is not the JSON type (a secret). */
  kinds?: Record<string, string>;
  /** How many times the node ran (a loop's steps run once per item). */
  passes: number;
  /** The step is running now. */
  running?: boolean;
  /** The id of the stored step record, when its outputs are only a preview here. */
  cutRunId?: string;
  cutSize?: number;
  overLimit?: boolean;
  /** Names whose value was changed in the inspector. */
  edited: string[];
};

/** Values the author changed in the inspector, by group id and variable name. They only feed single-step runs. */
export type Overrides = Record<string, Record<string, unknown>>;

export const SECRET_MASK = "••••••••";

export function typeName(v: unknown): string {
  if (v === null || v === undefined) return "null";
  if (Array.isArray(v)) return "array";
  return typeof v;
}

/** The steps of a graph in the order the data flows: each after the steps that lead to it, ties in the order they were drawn. */
export function orderNodes(graph: Pick<FlowGraph, "nodes" | "edges">): FlowNode[] {
  const index = new Map(graph.nodes.map((n, i) => [n.id, i]));
  const indeg = new Map(graph.nodes.map((n) => [n.id, 0]));
  const next = new Map<string, string[]>();
  for (const e of graph.edges) {
    if (!index.has(e.source) || !index.has(e.target) || e.source === e.target) continue;
    indeg.set(e.target, (indeg.get(e.target) ?? 0) + 1);
    next.set(e.source, [...(next.get(e.source) ?? []), e.target]);
  }
  const ready = graph.nodes.filter((n) => indeg.get(n.id) === 0).map((n) => n.id);
  const out: string[] = [];
  const done = new Set<string>();
  const take = (id: string) => {
    out.push(id);
    done.add(id);
    for (const t of next.get(id) ?? []) {
      indeg.set(t, (indeg.get(t) ?? 0) - 1);
      if (indeg.get(t) === 0) ready.push(t);
    }
  };
  while (ready.length) {
    ready.sort((a, b) => index.get(a)! - index.get(b)!);
    take(ready.shift()!);
  }
  // A cycle (a loop drawn back): what is left goes by the drawing order.
  for (const n of graph.nodes) if (!done.has(n.id)) out.push(n.id);
  const byId = new Map(graph.nodes.map((n) => [n.id, n]));
  // A step inside a loop follows the loop.
  const nested = out.filter((id) => byId.get(id)?.parent && byId.has(byId.get(id)!.parent!));
  const flat = out.filter((id) => !nested.includes(id));
  for (const id of nested) {
    const parent = byId.get(id)!.parent!;
    let at = flat.indexOf(parent);
    while (at >= 0 && at + 1 < flat.length && byId.get(flat[at + 1])?.parent === parent) at++;
    flat.splice(at < 0 ? flat.length : at + 1, 0, id);
  }
  return flat.map((id) => byId.get(id)!);
}

/** The environment as the inspector shows it: a secret is a mask, a number a number. */
export function envGroup(env: FlowGraph["env"]): { values: Record<string, unknown>; kinds: Record<string, string> } {
  const values: Record<string, unknown> = {};
  const kinds: Record<string, string> = {};
  for (const v of env ?? []) {
    if (v.type === "secret") {
      values[v.name] = v.has_value || v.value ? SECRET_MASK : "";
      kinds[v.name] = "secret";
    } else if (v.type === "number") {
      const n = Number(v.value);
      values[v.name] = v.value.trim() !== "" && Number.isFinite(n) ? n : v.value;
    } else values[v.name] = v.value;
  }
  return { values, kinds };
}

type RunLike = { id?: string; run_id?: string; status?: string; query?: string; conversation_id?: string; created_at?: string; inputs?: Record<string, unknown> };

/** The system values a run had. */
export function sysValues(flowId: string, run: RunLike | undefined): Record<string, unknown> {
  const sys: Record<string, unknown> = {};
  const id = run ? String(run.run_id ?? run.id ?? "") : "";
  if (id) sys.run_id = id;
  sys.flow_id = flowId;
  if (run?.query) sys.query = run.query;
  if (run?.conversation_id) sys.conversation_id = run.conversation_id;
  if (run?.created_at) sys.now = run.created_at;
  return sys;
}

const isRecord = (v: unknown): v is Record<string, unknown> => v !== null && typeof v === "object" && !Array.isArray(v);

/** What a big step left in the trace: a preview, with the size of the whole. */
function previewOf(out: Record<string, unknown>): { values: Record<string, unknown>; size: number; over: boolean } | null {
  if (out._truncated !== true) return null;
  const values = out._preview !== undefined ? { preview: out._preview } : {};
  return { values, size: typeof out._size === "number" ? out._size : 0, over: out._over_limit === true };
}

/**
 * The groups of variables a run left, in the order of the graph: the start inputs, each step that ran or is
 * running, the environment, then the system values. A step that ran many times shows its last pass.
 */
export function buildGroups(args: {
  flowId: string;
  graph: Pick<FlowGraph, "nodes" | "edges" | "env">;
  nodes: NodeRun[];
  run?: RunLike;
  overrides?: Overrides;
  titles?: { env: string; sys: string };
}): VarGroup[] {
  const { flowId, graph, nodes, run, overrides = {} } = args;
  const out: VarGroup[] = [];
  const byNode = new Map<string, NodeRun[]>();
  for (const n of nodes) byNode.set(n.node_id, [...(byNode.get(n.node_id) ?? []), n]);

  for (const node of orderNodes(graph)) {
    const runs = byNode.get(node.id);
    const isStart = node.type === "start" && !node.parent;
    if (!runs) {
      if (isStart && run?.inputs && Object.keys(run.inputs).length > 0) {
        out.push({ id: node.id, kind: "node", nodeId: node.id, title: node.title || node.id, type: "start", values: run.inputs, passes: 1, edited: [] });
      }
      continue;
    }
    const done = runs.filter((r) => r.status === "succeeded" || (r.status === "failed" && r.outputs && Object.keys(r.outputs).length > 0));
    const last = done[done.length - 1];
    const running = runs.some((r) => r.status === "running" || r.status === "retrying");
    if (!last && !running) continue;
    let values: Record<string, unknown> = last?.outputs ?? {};
    const cut = last ? previewOf(values) : null;
    if (cut) values = cut.values;
    if (isStart && Object.keys(values).length === 0 && run?.inputs) values = run.inputs;
    out.push({
      id: node.id,
      kind: "node",
      nodeId: node.id,
      title: node.title || last?.title || node.id,
      type: node.type,
      values,
      passes: Math.max(done.length, 1),
      running: running || undefined,
      cutRunId: cut ? last!.id : undefined,
      cutSize: cut?.size,
      overLimit: cut?.over || undefined,
      edited: [],
    });
  }
  const env = envGroup(graph.env);
  if (Object.keys(env.values).length > 0) {
    out.push({ id: "env", kind: "env", title: args.titles?.env ?? "env", type: "env", values: env.values, kinds: env.kinds, passes: 1, edited: [] });
  }
  if (nodes.length > 0 || run) {
    out.push({ id: "sys", kind: "sys", title: args.titles?.sys ?? "sys", type: "sys", values: sysValues(flowId, run), passes: 1, edited: [] });
  }
  return out.map((g) => applyOverrides(g, overrides[g.id]));
}

/** A group with the author's changed values in place of the run's. */
export function applyOverrides(g: VarGroup, o: Record<string, unknown> | undefined): VarGroup {
  if (!o || g.kind === "env") return g;
  const names = Object.keys(o);
  if (names.length === 0) return g;
  return { ...g, values: { ...g.values, ...o }, edited: names };
}

/** What a typed value means: JSON when it parses, else the text as it is. */
export function parseEdited(text: string): unknown {
  const t = text.trim();
  if (t === "") return "";
  try {
    return JSON.parse(t);
  } catch {
    return text;
  }
}

/** The text shown in the box when a value is edited. */
export function editText(v: unknown): string {
  return typeof v === "string" ? v : JSON.stringify(v, null, 2);
}

/** Set (or, with undefined, forget) one changed value. */
export function setOverride(o: Overrides, group: string, name: string, value: unknown): Overrides {
  const cur = { ...(o[group] ?? {}) };
  if (value === undefined) delete cur[name];
  else cur[name] = value;
  const next = { ...o, [group]: cur };
  if (Object.keys(cur).length === 0) delete next[group];
  return next;
}

export type FileInfo = { name: string; size?: number; type?: string };

/** A value that describes a file: a name, a size, and a link or a type. */
export function fileInfo(v: unknown): FileInfo | null {
  if (!isRecord(v)) return null;
  const name = typeof v.filename === "string" ? v.filename : typeof v.name === "string" ? v.name : "";
  const size = typeof v.size === "number" ? v.size : typeof v.size_bytes === "number" ? v.size_bytes : undefined;
  const type = typeof v.mime_type === "string" ? v.mime_type : typeof v.content_type === "string" ? v.content_type : undefined;
  const link = typeof v.url === "string" || typeof v.file_id === "string" || typeof v.id === "string";
  if (!name || size === undefined || !(type || link)) return null;
  return { name, size, type };
}

export function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1 << 20) return `${(n / 1024).toFixed(n < 10240 ? 1 : 0)} KB`;
  return `${(n / (1 << 20)).toFixed(1)} MB`;
}

/** Text over this many characters is cut in the list, with «show all». */
export const PREVIEW_CHARS = 140;

export function clipText(s: string, max = PREVIEW_CHARS): { text: string; cut: boolean } {
  const flat = s.replace(/\s+/g, " ").trim();
  if (s.length <= max && !s.includes("\n")) return { text: s, cut: false };
  return flat.length > max ? { text: `${flat.slice(0, max)}…`, cut: true } : { text: flat, cut: true };
}
