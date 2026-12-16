// Comparing two graphs: which steps and connections were added, removed or changed, and what changed in a step.
import type { FlowEdge, FlowGraph, FlowNode } from "../api";

export type FieldChange = { path: string; before: unknown; after: unknown; /** a step's own field (title, type…) rather than one of its settings */ own?: boolean };
export type StepDiff = { id: string; title: string; type: string; kind: "added" | "removed" | "changed"; changes: FieldChange[] };
export type EdgeDiff = { kind: "added" | "removed"; source: string; handle: string; target: string; sourceTitle: string; targetTitle: string };
export type GraphDiff = { steps: StepDiff[]; edges: EdgeDiff[] };

const NONE = Symbol("none");

/** A value as a flat list of paths to its leaves: {a: {b: 1}, c: [2]} → a.b, c.0. */
function flatten(v: unknown, prefix: string, out: Map<string, unknown>) {
  if (Array.isArray(v) && v.length > 0) v.forEach((x, i) => flatten(x, prefix ? `${prefix}.${i}` : String(i), out));
  else if (v && typeof v === "object" && !Array.isArray(v) && Object.keys(v).length > 0) {
    for (const [k, x] of Object.entries(v)) flatten(x, prefix ? `${prefix}.${k}` : k, out);
  } else out.set(prefix, v);
}

function leaves(n: FlowNode): { own: Map<string, unknown>; data: Map<string, unknown> } {
  const own = new Map<string, unknown>();
  own.set("title", n.title);
  own.set("type", n.type);
  own.set("parent", n.parent ?? "");
  if (n.on_error) flatten(n.on_error, "on_error", own);
  if (n.retry) flatten(n.retry, "retry", own);
  const data = new Map<string, unknown>();
  flatten(n.data ?? {}, "", data);
  data.delete("");
  return { own, data };
}

const same = (a: unknown, b: unknown) => JSON.stringify(a ?? null) === JSON.stringify(b ?? null);

function compareMaps(a: Map<string, unknown>, b: Map<string, unknown>, own: boolean, out: FieldChange[]) {
  const keys = [...new Set([...a.keys(), ...b.keys()])].sort();
  for (const k of keys) {
    const x = a.has(k) ? a.get(k) : NONE;
    const y = b.has(k) ? b.get(k) : NONE;
    if (x === NONE && y === NONE) continue;
    // A field that exists on only one side may still be "empty" on the other; show it only if it carries a value.
    const empty = (v: unknown) => v === NONE || v === "" || v === null || v === undefined || (Array.isArray(v) && v.length === 0);
    if (empty(x) && empty(y)) continue;
    if (x === NONE || y === NONE || !same(x, y)) out.push({ path: k, before: x === NONE ? undefined : x, after: y === NONE ? undefined : y, own });
  }
}

const edgeKey = (e: FlowEdge) => `${e.source}\u0000${e.source_handle ?? ""}\u0000${e.target}`;

/** What changed going from graph a to graph b. Positions and sizes are layout, not meaning, so they do not count. */
export function diffGraphs(a: FlowGraph, b: FlowGraph): GraphDiff {
  const before = new Map(a.nodes.map((n) => [n.id, n]));
  const after = new Map(b.nodes.map((n) => [n.id, n]));
  const steps: StepDiff[] = [];
  for (const n of b.nodes) {
    const o = before.get(n.id);
    if (!o) {
      steps.push({ id: n.id, title: n.title, type: n.type, kind: "added", changes: [] });
      continue;
    }
    const changes: FieldChange[] = [];
    const x = leaves(o);
    const y = leaves(n);
    compareMaps(x.own, y.own, true, changes);
    compareMaps(x.data, y.data, false, changes);
    if (changes.length > 0) steps.push({ id: n.id, title: n.title, type: n.type, kind: "changed", changes });
  }
  for (const n of a.nodes) if (!after.has(n.id)) steps.push({ id: n.id, title: n.title, type: n.type, kind: "removed", changes: [] });

  const title = (id: string) => after.get(id)?.title ?? before.get(id)?.title ?? id;
  const ea = new Map(a.edges.map((e) => [edgeKey(e), e]));
  const eb = new Map(b.edges.map((e) => [edgeKey(e), e]));
  const edges: EdgeDiff[] = [];
  const edge = (kind: EdgeDiff["kind"], e: FlowEdge): EdgeDiff => ({
    kind,
    source: e.source,
    handle: e.source_handle ?? "",
    target: e.target,
    sourceTitle: title(e.source),
    targetTitle: title(e.target),
  });
  for (const [k, e] of eb) if (!ea.has(k)) edges.push(edge("added", e));
  for (const [k, e] of ea) if (!eb.has(k)) edges.push(edge("removed", e));
  return { steps, edges };
}
