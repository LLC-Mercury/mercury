import { useMemo, useState } from "react";
import type { Flow, FlowGraph, NodeRun } from "../api";
import { Glyph } from "./NodeCard";
import { ancestors } from "./model";
import type { RunView } from "./RunPanel";
import { useFlowText, type FlowText } from "./strings";

type Group = { id: string; title: string; type: string; values: Record<string, unknown>; passes: number; sys?: boolean };

const SEG = /^[^\s{}.]+$/;
const MAX_ROWS = 100;

export function typeName(v: unknown): string {
  if (v === null || v === undefined) return "null";
  if (Array.isArray(v)) return "array";
  return typeof v;
}

/** The values a finished run left behind: its system values, and the outputs of each step that ran. */
export function runVariables(flow: Pick<Flow, "id" | "kind">, graph: FlowGraph, view: RunView): Group[] {
  const r = view.result as (Record<string, unknown> & { created_at?: string }) | undefined;
  const sys: Record<string, unknown> = {};
  const id = r ? String(("run_id" in r ? r.run_id : r.id) ?? "") : "";
  if (id) sys.run_id = id;
  sys.flow_id = flow.id;
  if (r && typeof r.query === "string" && r.query) sys.query = r.query;
  if (r?.conversation_id) sys.conversation_id = r.conversation_id;
  if (r?.created_at) sys.now = r.created_at;
  const out: Group[] = [{ id: "sys", title: "sys", type: "sys", values: sys, passes: 1, sys: true }];

  const byNode = new Map<string, NodeRun[]>();
  for (const n of view.nodes) {
    if (n.status !== "succeeded" && !(n.status === "failed" && n.outputs && Object.keys(n.outputs).length > 0)) continue;
    byNode.set(n.node_id, [...(byNode.get(n.node_id) ?? []), n]);
  }
  const start = view.nodes.find((n) => n.node_type === "start");
  const inputs = r && typeof r.inputs === "object" && r.inputs ? (r.inputs as Record<string, unknown>) : undefined;
  for (const [nodeId, runs] of byNode) {
    const last = runs[runs.length - 1];
    const title = graph.nodes.find((n) => n.id === nodeId)?.title || last.title || nodeId;
    out.push({ id: nodeId, title, type: last.node_type, values: last.outputs ?? {}, passes: runs.length });
  }
  if (start && !byNode.has(start.node_id) && inputs) out.splice(1, 0, { id: start.node_id, title: start.title, type: "start", values: inputs, passes: 1 });
  return out;
}

function preview(v: unknown, ft: FlowText): string {
  if (v === null || v === undefined) return "null";
  if (Array.isArray(v)) return ft.varsItems(v.length);
  if (typeof v === "object") return ft.varsKeys(Object.keys(v as object).length);
  if (typeof v === "string") return v === "" ? ft.varsEmptyValue : v.length > 140 ? `${v.slice(0, 140)}…` : v;
  return String(v);
}

const isBranch = (v: unknown) => v !== null && typeof v === "object" && Object.keys(v as object).length > 0;

/** Every path that can be folded open under a value, for «expand all». */
function branchPaths(v: unknown, path: string, out: string[]) {
  if (!isBranch(v)) return;
  out.push(path);
  const entries = Array.isArray(v) ? v.slice(0, MAX_ROWS).map((x, i) => [String(i), x] as const) : Object.entries(v as object);
  for (const [k, x] of entries) branchPaths(x, `${path}.${k}`, out);
}

export function VarInspector({ flow, graph, view }: { flow: Pick<Flow, "id" | "kind">; graph: FlowGraph; view: RunView }) {
  const ft = useFlowText();
  const groups = useMemo(() => runVariables(flow, graph, view), [flow, graph, view]);
  const [at, setAt] = useState("");
  const [open, setOpen] = useState<Set<string>>(new Set());
  const [closed, setClosed] = useState<Set<string>>(new Set(["sys"]));
  const [copied, setCopied] = useState("");

  if (groups.length <= 1 && view.nodes.length === 0) return <p className="muted trace-empty">{ft.varsEmpty}</p>;

  const visible = (() => {
    if (!at) return groups;
    const allowed = new Set(ancestors(graph, at).map((n) => n.id));
    allowed.add("sys");
    return groups.filter((g) => allowed.has(g.id));
  })();
  const stepsRan = groups.filter((g) => !g.sys);

  const toggle = (path: string) =>
    setOpen((cur) => {
      const next = new Set(cur);
      if (!next.delete(path)) next.add(path);
      return next;
    });
  const expandAll = () => {
    const all: string[] = [];
    for (const g of visible) branchPaths(g.values, g.id, all);
    setOpen(new Set(all));
    setClosed(new Set());
  };
  const copy = (ref: string) => {
    navigator.clipboard?.writeText(`{{${ref}}}`).then(() => {
      setCopied(ref);
      window.setTimeout(() => setCopied((c) => (c === ref ? "" : c)), 1200);
    });
  };

  const row = (key: string, value: unknown, path: string, ref: string | null, depth: number) => {
    const branch = isBranch(value);
    const isOpen = open.has(path);
    const entries = !branch ? [] : Array.isArray(value) ? (value as unknown[]).slice(0, MAX_ROWS).map((x, i) => [String(i), x] as const) : Object.entries(value as object);
    const total = !branch ? 0 : Array.isArray(value) ? (value as unknown[]).length : entries.length;
    return (
      <li key={path} className="var-item">
        <div className="var-row" style={{ paddingLeft: depth * 14 }}>
          {branch ? (
            <button type="button" className="var-fold" aria-expanded={isOpen} aria-label={isOpen ? ft.varsCollapse : ft.varsExpand} onClick={() => toggle(path)}>
              <span aria-hidden="true">{isOpen ? "▾" : "▸"}</span>
            </button>
          ) : (
            <span className="var-fold" aria-hidden="true" />
          )}
          <span className="var-key mono">{key}</span>
          <span className="var-type" data-type={typeName(value)}>
            {typeName(value)}
          </span>
          <span className="var-val" data-type={typeName(value)} title={typeof value === "string" ? value : undefined}>
            {preview(value, ft)}
          </span>
          {ref && (
            <button type="button" className="var-copy btn-text" title={`{{${ref}}}`} aria-label={`${ft.varsCopy}: {{${ref}}}`} onClick={() => copy(ref)}>
              {copied === ref ? ft.varsCopied : "{{ }}"}
            </button>
          )}
        </div>
        {branch && isOpen && (
          <ul className="var-tree">
            {entries.map(([k, x]) => row(k, x, `${path}.${k}`, ref && SEG.test(k) ? `${ref}.${k}` : null, depth + 1))}
            {total > entries.length && <li className="muted var-more">… {total - entries.length}</li>}
          </ul>
        )}
      </li>
    );
  };

  return (
    <section className="vars">
      <div className="vars-bar">
        <label className="field vars-at">
          <span className="field-label">{ft.varsAt}</span>
          <select value={at} onChange={(e) => setAt(e.target.value)}>
            <option value="">{ft.varsAll}</option>
            {stepsRan.map((g) => (
              <option key={g.id} value={g.id}>
                {g.title} ({g.id})
              </option>
            ))}
          </select>
        </label>
        <div className="vars-bulk">
          <button type="button" className="btn-text" onClick={expandAll}>
            {ft.varsExpandAll}
          </button>
          <button
            type="button"
            className="btn-text"
            onClick={() => {
              setOpen(new Set());
              setClosed(new Set(["sys"]));
            }}
          >
            {ft.varsCollapseAll}
          </button>
        </div>
      </div>
      <ul className="var-tree var-groups">
        {visible.map((g) => {
          const isOpen = !closed.has(g.id);
          const keys = Object.keys(g.values);
          return (
            <li key={g.id} className="var-group">
              <button
                type="button"
                className="var-head"
                aria-expanded={isOpen}
                onClick={() =>
                  setClosed((cur) => {
                    const next = new Set(cur);
                    if (!next.delete(g.id)) next.add(g.id);
                    return next;
                  })
                }
              >
                <span className="var-fold" aria-hidden="true">
                  {isOpen ? "▾" : "▸"}
                </span>
                {g.sys ? null : (
                  <span className="trace-glyph">
                    <Glyph type={g.type} />
                  </span>
                )}
                <span className="var-title">{g.sys ? ft.varsSys : g.title}</span>
                {!g.sys && <span className="muted mono">{g.id}</span>}
                {g.passes > 1 && <span className="muted var-pass">{ft.varsIter(g.passes, g.passes)}</span>}
              </button>
              {isOpen && (
                <ul className="var-tree">
                  {keys.length === 0 && <li className="muted var-more">{ft.varsNoOutputs}</li>}
                  {keys.map((k) => row(k, g.values[k], `${g.id}.${k}`, SEG.test(k) ? `${g.id}.${k}` : null, 0))}
                </ul>
              )}
            </li>
          );
        })}
      </ul>
    </section>
  );
}
