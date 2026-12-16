// The flow graph as a Yjs document.
//
// Layout (what converges, and how):
//   nodes  Y.Map<id, Y.Map>   one map per step. Every field is its own key, so two people
//                             changing different fields of one step both win. The fields
//                             type/title/parent/position/size/on_error/retry are plain values
//                             (last writer wins per field). "data" is a nested Y.Map with one key
//                             per top-level setting: text settings (prompt, system, code,
//                             template ...) are Y.Text and merge character by character; the
//                             rest (lists of fields, conditions, headers ...) are plain JSON values,
//                             last writer wins per setting.
//   edges  Y.Map<id, JSON>    an edge is replaced whole (it has no fields worth merging).
//   notes  Y.Map<id, Y.Map>   like steps, with "text" as Y.Text.
//   meta   Y.Map              "ready" (the base was written) and "name" (last writer wins).
// Array order of the graph is kept in an "o" counter per entry.
//
// Why per-field maps and Y.Text for text, rather than one JSON blob per step: with a blob,
// two people editing two different settings of one step would overwrite each other. With
// per-field values they do not, and only a simultaneous edit of the *same* non-text field loses one side.
import * as Y from "yjs";
import type { FlowEdge, FlowGraph, FlowNode, FlowNote } from "../../api";

/** Origins of transactions. Only LOCAL is undoable by the person's own undo. */
export const LOCAL = "local";
export const REMOTE = "remote";
export const MERGE = "merge";
export const SEED = "seed";

type Plain = Record<string, unknown>;
const NODE_FIELDS = ["type", "title", "parent", "position", "size", "on_error", "retry"] as const;
const NOTE_FIELDS = ["color", "position", "size"] as const;

export const roots = (doc: Y.Doc) => ({
  nodes: doc.getMap<Y.Map<unknown>>("nodes"),
  edges: doc.getMap<Plain>("edges"),
  notes: doc.getMap<Y.Map<unknown>>("notes"),
  meta: doc.getMap<unknown>("meta"),
});

export const isReady = (doc: Y.Doc) => roots(doc).meta.get("ready") === true;

export function deepEq(a: unknown, b: unknown): boolean {
  if (a === b) return true;
  if (typeof a !== "object" || typeof b !== "object" || a === null || b === null) return false;
  if (Array.isArray(a) !== Array.isArray(b)) return false;
  if (Array.isArray(a)) {
    const y = b as unknown[];
    return a.length === y.length && a.every((v, i) => deepEq(v, y[i]));
  }
  const x = a as Plain;
  const y = b as Plain;
  const ka = Object.keys(x).filter((k) => x[k] !== undefined);
  const kb = Object.keys(y).filter((k) => y[k] !== undefined);
  return ka.length === kb.length && ka.every((k) => deepEq(x[k], y[k]));
}

const clone = <T,>(v: T): T => (v !== null && typeof v === "object" ? (JSON.parse(JSON.stringify(v)) as T) : v);

/** Edits ytext into next with one delete and one insert around the common prefix and suffix. */
export function setText(ytext: Y.Text, next: string) {
  const cur = ytext.toString();
  if (cur === next) return;
  let a = 0;
  const max = Math.min(cur.length, next.length);
  while (a < max && cur.charCodeAt(a) === next.charCodeAt(a)) a++;
  let b = 0;
  while (b < max - a && cur.charCodeAt(cur.length - 1 - b) === next.charCodeAt(next.length - 1 - b)) b++;
  if (cur.length - a - b > 0) ytext.delete(a, cur.length - a - b);
  if (next.length - a - b > 0) ytext.insert(a, next.slice(a, next.length - b));
}

function writeValue(m: Y.Map<unknown>, key: string, v: unknown) {
  if (v === undefined) {
    if (m.has(key)) m.delete(key);
    return;
  }
  const cur = m.get(key);
  if (typeof v === "string" && cur instanceof Y.Text) return setText(cur, v);
  if (typeof v === "string") {
    const t = new Y.Text();
    m.set(key, t);
    t.insert(0, v);
    return;
  }
  if (!(cur instanceof Y.Text) && deepEq(cur, v)) return;
  m.set(key, clone(v));
}

function writeData(m: Y.Map<unknown>, data: Plain) {
  let d = m.get("data");
  if (!(d instanceof Y.Map)) {
    d = new Y.Map<unknown>();
    m.set("data", d);
  }
  const dm = d as Y.Map<unknown>;
  for (const k of [...dm.keys()]) if (!(k in data) || data[k] === undefined) dm.delete(k);
  for (const [k, v] of Object.entries(data)) writeValue(dm, k, v);
}

/** Writes the differences between the document and graph into the document (one transaction). */
export function writeGraph(doc: Y.Doc, g: FlowGraph, name: string | undefined, origin: string) {
  const { nodes, edges, notes, meta } = roots(doc);
  doc.transact(() => {
    g.nodes.forEach((n, i) => {
      let m = nodes.get(n.id);
      if (!m) {
        m = new Y.Map<unknown>();
        nodes.set(n.id, m);
      }
      if (m.get("o") !== i) m.set("o", i);
      for (const f of NODE_FIELDS) writeValue(m, f, (n as unknown as Plain)[f]);
      writeData(m, n.data ?? {});
    });
    for (const id of [...nodes.keys()]) if (!g.nodes.some((n) => n.id === id)) nodes.delete(id);

    const eids = new Set(g.edges.map((e) => e.id));
    g.edges.forEach((e, i) => {
      const v = { s: e.source, h: e.source_handle ?? null, t: e.target, o: i };
      if (!deepEq(edges.get(e.id), v)) edges.set(e.id, v);
    });
    for (const id of [...edges.keys()]) if (!eids.has(id)) edges.delete(id);

    g.notes.forEach((n, i) => {
      let m = notes.get(n.id);
      if (!m) {
        m = new Y.Map<unknown>();
        notes.set(n.id, m);
      }
      if (m.get("o") !== i) m.set("o", i);
      for (const f of NOTE_FIELDS) writeValue(m, f, (n as unknown as Plain)[f]);
      writeValue(m, "text", n.text ?? "");
    });
    for (const id of [...notes.keys()]) if (!g.notes.some((n) => n.id === id)) notes.delete(id);

    if (name !== undefined && meta.get("name") !== name) meta.set("name", name);
  }, origin);
}

/** Fills an empty document from the saved draft: the "base" the room hands to newcomers. */
export function seedDoc(doc: Y.Doc, g: FlowGraph, name: string) {
  writeGraph(doc, g, name, SEED);
  doc.transact(() => roots(doc).meta.set("ready", true), SEED);
}

const val = (v: unknown): unknown => (v instanceof Y.Text ? v.toString() : v instanceof Y.Map ? undefined : clone(v));

/**
 * Reads the graph out of the document. Steps, edges and notes that did not change keep
 * the objects of prev, so the canvas does not redraw them.
 */
export function readGraph(doc: Y.Doc, prev?: FlowGraph): { graph: FlowGraph; name: string | undefined } {
  const { nodes, edges, notes, meta } = roots(doc);
  const before = new Map<string, unknown>();
  if (prev) {
    for (const n of prev.nodes) before.set("n:" + n.id, n);
    for (const e of prev.edges) before.set("e:" + e.id, e);
    for (const n of prev.notes) before.set("t:" + n.id, n);
  }
  const keep = <T,>(key: string, next: T): T => {
    const old = before.get(key) as T | undefined;
    return old !== undefined && deepEq(old, next) ? old : next;
  };

  const ns: { o: number; n: FlowNode }[] = [];
  for (const [id, m] of nodes.entries()) {
    const n: Plain = { id };
    for (const f of NODE_FIELDS) {
      const v = val(m.get(f));
      if (v !== undefined) n[f] = v;
    }
    const data: Plain = {};
    const d = m.get("data");
    if (d instanceof Y.Map) for (const [k, v] of d.entries()) data[k] = val(v);
    n.data = data;
    if (n.position === undefined) n.position = { x: 0, y: 0 };
    ns.push({ o: (m.get("o") as number) ?? 0, n: keep("n:" + id, n as unknown as FlowNode) });
  }
  ns.sort((a, b) => a.o - b.o || (a.n.id < b.n.id ? -1 : 1));
  const have = new Set(ns.map((x) => x.n.id));

  const es: { o: number; e: FlowEdge }[] = [];
  for (const [id, v] of edges.entries()) {
    if (!have.has(v.s as string) || !have.has(v.t as string)) continue; // an end was deleted
    const e: FlowEdge = { id, source: v.s as string, target: v.t as string };
    if (v.h) e.source_handle = v.h as string;
    es.push({ o: (v.o as number) ?? 0, e: keep("e:" + id, e) });
  }
  es.sort((a, b) => a.o - b.o || (a.e.id < b.e.id ? -1 : 1));

  const ts: { o: number; n: FlowNote }[] = [];
  for (const [id, m] of notes.entries()) {
    const n: Plain = { id, text: val(m.get("text")) ?? "" };
    for (const f of NOTE_FIELDS) {
      const v = val(m.get(f));
      if (v !== undefined) n[f] = v;
    }
    ts.push({ o: (m.get("o") as number) ?? 0, n: keep("t:" + id, n as unknown as FlowNote) });
  }
  ts.sort((a, b) => a.o - b.o || (a.n.id < b.n.id ? -1 : 1));

  const name = meta.get("name");
  return { graph: { nodes: ns.map((x) => x.n), edges: es.map((x) => x.e), notes: ts.map((x) => x.n) }, name: typeof name === "string" ? name : undefined };
}

// ---- three-way merge of an outside write ----

type Conflict = "doc" | "theirs";

function mergeFields<T extends object>(base: T, theirs: T, cur: T, prefer: Conflict, nested?: string): T {
  const out = { ...cur } as Plain;
  const b = base as Plain;
  const t = theirs as Plain;
  const c = cur as Plain;
  for (const k of new Set([...Object.keys(b), ...Object.keys(t)])) {
    if (deepEq(b[k], t[k])) continue;
    if (k === nested && b[k] && t[k] && c[k] && typeof c[k] === "object") {
      out[k] = mergeFields(b[k] as Plain, t[k] as Plain, c[k] as Plain, prefer);
      continue;
    }
    if (deepEq(c[k], b[k]) || prefer === "theirs") {
      if (t[k] === undefined) delete out[k];
      else out[k] = t[k];
    }
  }
  return out as T;
}

function mergeList<T extends { id: string }>(base: T[], theirs: T[], cur: T[], prefer: Conflict, nested?: string): T[] {
  const bm = new Map(base.map((x) => [x.id, x]));
  const tm = new Map(theirs.map((x) => [x.id, x]));
  const out = new Map(cur.map((x) => [x.id, x]));
  for (const id of new Set([...bm.keys(), ...tm.keys()])) {
    const b = bm.get(id);
    const t = tm.get(id);
    const c = out.get(id);
    if (deepEq(b, t)) continue;
    if (!t) {
      if (c && (prefer === "theirs" || deepEq(c, b))) out.delete(id); // they deleted it, and we did not touch it
    } else if (!b) {
      if (!c) out.set(id, t); // they added it
    } else if (c) {
      out.set(id, mergeFields(b, t, c, prefer, nested));
    }
  }
  // Keep our order, theirs-only entries go last in their order.
  const order = [...cur.map((x) => x.id), ...theirs.map((x) => x.id)];
  return [...new Set(order)].filter((id) => out.has(id)).map((id) => out.get(id)!);
}

/**
 * Applies what changed from base to theirs onto the document: a setting changed on
 * their side and untouched here is taken; one changed on both sides keeps the document's
 * value (prefer "doc") or theirs. Used when the draft was changed outside the room.
 */
export function mergeInto(doc: Y.Doc, base: FlowGraph, theirs: FlowGraph, prefer: Conflict, origin = MERGE) {
  const cur = readGraph(doc).graph;
  const next: FlowGraph = {
    nodes: mergeList(base.nodes, theirs.nodes, cur.nodes, prefer, "data"),
    edges: mergeList(base.edges, theirs.edges, cur.edges, prefer),
    notes: mergeList(base.notes ?? [], theirs.notes ?? [], cur.notes, prefer),
  };
  next.edges = next.edges.filter((e) => next.nodes.some((n) => n.id === e.source) && next.nodes.some((n) => n.id === e.target));
  if (!deepEq(next, cur)) writeGraph(doc, next, undefined, origin);
}
