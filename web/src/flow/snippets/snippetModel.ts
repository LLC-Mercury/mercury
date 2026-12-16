// Snippets on the client: cutting a fragment out of a flow, and putting a saved
// fragment into one. Pure functions with no UI, so they can be tested alone.
// The server finds a fragment's inputs and outputs the same way (see
// internal/flow/snippets.go).
import type { FlowEdge, FlowGraph, FlowNode } from "../../api";

/** A value the fragment reads from outside: a reference "node.output" to a step that is not part of it. */
export type SnippetInput = { ref: string; label: string };
export type SnippetOutput = { node: string; title: string; outputs: { name: string; type: string }[] };

export type Snippet = {
  id: string;
  orbit_id: string;
  name: string;
  description: string;
  icon: string;
  nodes: FlowNode[];
  edges: FlowEdge[];
  inputs: SnippetInput[];
  outputs: SnippetOutput[];
  created_by: string;
  created_at: string;
  updated_at: string;
};

/** The names that are not steps: the run's own values and the loop's. */
const RESERVED = new Set(["sys", "env", "loop", "item", "index"]);

// {{node.path}}, with an optional filter tail ({{ a.b | upper }}); the same shape the server reads.
const REF_RE = /(\{\{\s*)([A-Za-z_][A-Za-z0-9_]*)((?:\.(?:[^\s{}.|[]|\[[^\]{}]*\])+)+)(\s*(?:\|[^{}]*)?\}\})/g;

/** Splits ".text.more[0]" into its first segment "text" and the rest ".more[0]". */
export function splitPath(path: string): { first: string; rest: string } {
  const body = path.slice(1);
  const cut = body.search(/[.[]/);
  return cut < 0 ? { first: body, rest: "" } : { first: body.slice(0, cut), rest: body.slice(cut) };
}

/** Calls fn for every reference in text; a returned "node.output" replaces the node and the first path segment. */
export function rewriteRefs(text: string, fn: (node: string, output: string) => string | null): string {
  return text.replace(REF_RE, (whole, open: string, node: string, path: string, tail: string) => {
    const { first, rest } = splitPath(path);
    const to = fn(node, first);
    if (!to) return whole;
    return `${open}${to}${rest}${tail}`;
  });
}

/** rewriteRefs over every string inside a JSON value (the value is not changed; a copy is returned). */
export function rewriteValue<T>(v: T, fn: (node: string, output: string) => string | null): T {
  if (typeof v === "string") return rewriteRefs(v, fn) as T;
  if (Array.isArray(v)) return v.map((x) => rewriteValue(x, fn)) as T;
  if (v && typeof v === "object") {
    const out: Record<string, unknown> = {};
    for (const [k, x] of Object.entries(v)) out[k] = rewriteValue(x, fn);
    return out as T;
  }
  return v;
}

function eachString(v: unknown, fn: (s: string) => void) {
  if (typeof v === "string") fn(v);
  else if (Array.isArray(v)) v.forEach((x) => eachString(x, fn));
  else if (v && typeof v === "object") Object.values(v).forEach((x) => eachString(x, fn));
}

/** The outside values a group of steps reads, once each, in order of first use. */
export function fragmentInputs(nodes: FlowNode[]): SnippetInput[] {
  const inside = new Set(nodes.map((n) => n.id));
  const seen = new Set<string>();
  const out: SnippetInput[] = [];
  for (const n of nodes) {
    eachString(n.data, (s) => {
      rewriteRefs(s, (node, output) => {
        const ref = `${node}.${output}`;
        if (!inside.has(node) && !RESERVED.has(node) && !seen.has(ref)) {
          seen.add(ref);
          out.push({ ref, label: ref });
        }
        return null;
      });
    });
  }
  return out;
}

/**
 * Cuts the selected steps out of a graph: whatever a selected loop holds comes
 * along, the Start step does not, and only connections between the chosen steps
 * stay. A step whose loop is not chosen leaves it (it keeps its place on the canvas).
 */
export function extractFragment(g: FlowGraph, ids: Iterable<string>): { nodes: FlowNode[]; edges: FlowEdge[] } {
  const byId = new Map(g.nodes.map((n) => [n.id, n]));
  const chosen = new Set<string>();
  for (const id of ids) {
    const n = byId.get(id);
    if (n && n.type !== "start") chosen.add(id);
  }
  for (const n of g.nodes) if (n.parent && chosen.has(n.parent) && n.type !== "start") chosen.add(n.id);
  const nodes: FlowNode[] = [];
  for (const n of g.nodes) {
    if (!chosen.has(n.id)) continue;
    const c = structuredClone(n);
    if (c.parent && !chosen.has(c.parent)) {
      const p = byId.get(c.parent);
      c.position = { x: n.position.x + (p?.position.x ?? 0), y: n.position.y + (p?.position.y ?? 0) };
      delete c.parent;
    }
    nodes.push(c);
  }
  const edges = g.edges.filter((e) => chosen.has(e.source) && chosen.has(e.target)).map((e) => ({ ...e }));
  return { nodes, edges };
}

const edgeKey = (e: { source: string; source_handle?: string; target: string }) => `${e.source}:${e.source_handle ?? ""}>${e.target}`;

/** An id for a step that is free in the flow: the old one when nothing uses it, else the old one with a number. */
function freshId(old: string, taken: Set<string>): string {
  if (!taken.has(old)) return old;
  const base = old.replace(/\d+$/, "") || "step";
  for (let i = 2; ; i++) {
    const id = `${base}${i}`.slice(0, 40);
    if (!taken.has(id)) return id;
  }
}

export type Instance = {
  nodes: FlowNode[];
  edges: FlowEdge[];
  /** Old id -> new id. */
  idMap: Record<string, string>;
  /** New ids of the steps nothing inside the fragment connects into. */
  heads: string[];
  /** Inputs left without a variable: their references still point at the old names. */
  unmapped: string[];
};

/**
 * Makes the steps of a snippet ready to go into graph g: fresh ids, the
 * references between them remapped, references to outside values pointed at
 * the variables in mapping (input ref -> "node.output"; an empty or missing
 * entry leaves the reference as it was, for the checklist to flag). The
 * top-level steps keep their layout with their top-left corner at origin.
 */
export function instantiate(
  s: Pick<Snippet, "nodes" | "edges" | "inputs">,
  g: FlowGraph,
  opts: { origin: { x: number; y: number }; mapping?: Record<string, string> },
): Instance {
  const mapping = opts.mapping ?? {};
  const unmapped = s.inputs.filter((i) => !mapping[i.ref]).map((i) => i.ref);
  const taken = new Set<string>([...RESERVED, ...g.nodes.map((n) => n.id)]);
  // The names an unmapped reference still uses must not become one of the new steps.
  for (const r of unmapped) taken.add(r.split(".")[0]);
  const idMap: Record<string, string> = {};
  for (const n of s.nodes) {
    const id = freshId(n.id, taken);
    taken.add(id);
    idMap[n.id] = id;
  }
  const fix = (node: string, output: string): string | null => {
    if (idMap[node]) return `${idMap[node]}.${output}`;
    return mapping[`${node}.${output}`] || null;
  };
  const top = s.nodes.filter((n) => !n.parent);
  const minX = top.length ? Math.min(...top.map((n) => n.position.x)) : 0;
  const minY = top.length ? Math.min(...top.map((n) => n.position.y)) : 0;
  const nodes: FlowNode[] = s.nodes.map((n) => {
    const c = structuredClone(n);
    c.id = idMap[n.id];
    c.data = rewriteValue(c.data, fix);
    if (c.parent) c.parent = idMap[c.parent] ?? undefined;
    else c.position = { x: Math.round(opts.origin.x + n.position.x - minX), y: Math.round(opts.origin.y + n.position.y - minY) };
    if (!c.parent) delete c.parent;
    return c;
  });
  const edges: FlowEdge[] = s.edges.map((e) => {
    const x = { ...e, source: idMap[e.source] ?? e.source, target: idMap[e.target] ?? e.target };
    return { ...x, id: edgeKey(x) };
  });
  const hasIn = new Set(edges.map((e) => e.target));
  const heads = nodes.filter((n) => !n.parent && !hasIn.has(n.id)).map((n) => n.id);
  return { nodes, edges, idMap, heads, unmapped };
}

/** The width and height a fragment takes on the canvas (top-level steps only; a rough box, for placing it). */
export function fragmentBox(nodes: FlowNode[], nodeW = 248, nodeH = 96): { w: number; h: number } {
  const top = nodes.filter((n) => !n.parent);
  if (!top.length) return { w: nodeW, h: nodeH };
  const x0 = Math.min(...top.map((n) => n.position.x));
  const y0 = Math.min(...top.map((n) => n.position.y));
  return {
    w: Math.max(...top.map((n) => n.position.x + (n.size?.w ?? nodeW))) - x0,
    h: Math.max(...top.map((n) => n.position.y + (n.size?.h ?? nodeH))) - y0,
  };
}
