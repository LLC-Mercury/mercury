import { useMemo, useState } from "react";
import { api, type Flow, type FlowGraph } from "../api";
import { Glyph } from "./NodeCard";
import { ancestors } from "./model";
import type { RunView } from "./RunPanel";
import { useFlowText, type FlowText } from "./strings";
import {
  buildGroups,
  editText,
  fileInfo,
  formatBytes,
  clipText,
  parseEdited,
  setOverride,
  typeName,
  type Overrides,
  type VarGroup,
} from "./varModel";

const SEG = /^[^\s{}.]+$/;
const MAX_ROWS = 100;

export { typeName };

function preview(v: unknown, ft: FlowText): string {
  if (v === null || v === undefined) return "null";
  const file = fileInfo(v);
  if (file) return ft.varsFileOf(file.name, file.size === undefined ? "?" : formatBytes(file.size));
  if (Array.isArray(v)) return ft.varsItems(v.length);
  if (typeof v === "object") return ft.varsKeys(Object.keys(v as object).length);
  if (typeof v === "string") return v === "" ? ft.varsEmptyValue : clipText(v).text;
  return String(v);
}

const isBranch = (v: unknown) => v !== null && typeof v === "object" && !fileInfo(v) && Object.keys(v as object).length > 0;

/** Every path that can be folded open under a value, for «expand all». */
function branchPaths(v: unknown, path: string, out: string[]) {
  if (!isBranch(v)) return;
  out.push(path);
  const entries = Array.isArray(v) ? v.slice(0, MAX_ROWS).map((x, i) => [String(i), x] as const) : Object.entries(v as object);
  for (const [k, x] of entries) branchPaths(x, `${path}.${k}`, out);
}

/** The values of the latest test run, by step, in the order of the graph; they follow the run's events while it streams. */
export function VarInspector(props: {
  orbitId: string;
  flow: Pick<Flow, "id" | "kind">;
  graph: FlowGraph;
  view: RunView;
  /** Select a step on the canvas and bring it into view. */
  onFocusNode?: (id: string) => void;
  /** Values changed here, used as the inputs of a single-step run. */
  overrides?: Overrides;
  onOverrides?: (next: Overrides) => void;
  /** Forget the shown values. */
  onClear?: () => void;
  canEdit?: boolean;
}) {
  const { orbitId, flow, graph, view, onFocusNode, overrides = {}, onOverrides, onClear, canEdit = false } = props;
  const ft = useFlowText();
  const run = view.result as ({ created_at?: string; inputs?: Record<string, unknown> } & Record<string, unknown>) | undefined;
  const runId = run ? String(("run_id" in run ? run.run_id : run.id) ?? "") : "";
  const groups = useMemo(
    () =>
      buildGroups({
        flowId: flow.id,
        graph,
        nodes: view.nodes,
        run: run as never,
        overrides,
        titles: { env: ft.varsEnv, sys: ft.varsSys },
      }),
    [flow.id, graph, view.nodes, run, overrides, ft.varsEnv, ft.varsSys],
  );
  const [at, setAt] = useState("");
  const [open, setOpen] = useState<Set<string>>(new Set());
  const [closed, setClosed] = useState<Set<string>>(new Set(["sys", "env"]));
  const [copied, setCopied] = useState("");
  const [shown, setShown] = useState<Set<string>>(new Set());
  const [editing, setEditing] = useState<{ path: string; group: string; name: string; text: string } | null>(null);
  const [fulls, setFulls] = useState<Record<string, { value: unknown } | "loading" | "error">>({});

  const empty = view.nodes.length === 0 && !view.result;
  if (empty) return <p className="muted trace-empty">{ft.varsEmpty}</p>;

  const stepGroups = groups.filter((g) => g.kind === "node");
  const visible = (() => {
    if (!at) return groups;
    const allowed = new Set(ancestors(graph, at).map((n) => n.id));
    return groups.filter((g) => g.kind !== "node" || allowed.has(g.id));
  })();

  const flip = (set: Set<string>, key: string) => {
    const next = new Set(set);
    if (!next.delete(key)) next.add(key);
    return next;
  };
  const expandAll = () => {
    const all: string[] = [];
    for (const g of visible) for (const [k, v] of Object.entries(valuesOf(g))) branchPaths(v, `${g.id}.${k}`, all);
    setOpen(new Set(all));
    setClosed(new Set());
  };
  const copy = (ref: string) => {
    navigator.clipboard?.writeText(`{{${ref}}}`).then(() => {
      setCopied(ref);
      window.setTimeout(() => setCopied((c) => (c === ref ? "" : c)), 1200);
    });
  };

  /** The values of a group, the whole output in place of a preview once it was loaded. */
  function valuesOf(g: VarGroup): Record<string, unknown> {
    const f = g.cutRunId ? fulls[g.cutRunId] : undefined;
    if (f && typeof f === "object" && "value" in f && f.value && typeof f.value === "object" && !Array.isArray(f.value)) {
      return { ...(f.value as Record<string, unknown>), ...Object.fromEntries(g.edited.map((k) => [k, g.values[k]])) };
    }
    return g.values;
  }
  async function loadFull(g: VarGroup) {
    if (!g.cutRunId || !runId) return;
    setFulls((x) => ({ ...x, [g.cutRunId!]: "loading" }));
    try {
      const value = await api.flowNodeOutputs(orbitId, flow.id, runId, g.cutRunId);
      setFulls((x) => ({ ...x, [g.cutRunId!]: { value } }));
    } catch {
      setFulls((x) => ({ ...x, [g.cutRunId!]: "error" }));
    }
  }
  function download(g: VarGroup) {
    const f = g.cutRunId ? fulls[g.cutRunId] : undefined;
    if (!f || typeof f !== "object") return;
    const url = URL.createObjectURL(new Blob([JSON.stringify(f.value, null, 2)], { type: "application/json" }));
    const a = document.createElement("a");
    a.href = url;
    a.download = `${g.id}.json`;
    a.click();
    URL.revokeObjectURL(url);
  }

  const startEdit = (g: VarGroup, name: string, value: unknown, path: string) => setEditing({ path, group: g.id, name, text: editText(value) });
  const applyEdit = () => {
    if (!editing || !onOverrides) return;
    onOverrides(setOverride(overrides, editing.group, editing.name, parseEdited(editing.text)));
    setEditing(null);
  };

  const row = (g: VarGroup, key: string, value: unknown, path: string, ref: string | null, depth: number) => {
    const branch = isBranch(value);
    const isOpen = open.has(path);
    const top = depth === 0;
    const secret = g.kind === "env" && g.kinds?.[key] === "secret";
    const edited = top && g.edited.includes(key);
    const editable = canEdit && top && g.kind !== "env" && Boolean(onOverrides) && !g.running;
    const entries = !branch ? [] : Array.isArray(value) ? (value as unknown[]).slice(0, MAX_ROWS).map((x, i) => [String(i), x] as const) : Object.entries(value as object);
    const total = !branch ? 0 : Array.isArray(value) ? (value as unknown[]).length : entries.length;
    const text = typeof value === "string" ? value : "";
    const clipped = text ? clipText(text) : null;
    const full = shown.has(path);
    const typeLabel = secret ? "secret" : fileInfo(value) ? "file" : typeName(value);
    return (
      <li key={path} className="var-item" data-edited={edited || undefined}>
        <div className="var-row" style={{ paddingLeft: depth * 14 }}>
          {branch ? (
            <button type="button" className="var-fold" aria-expanded={isOpen} aria-label={isOpen ? ft.varsCollapse : ft.varsExpand} onClick={() => setOpen((s) => flip(s, path))}>
              <span aria-hidden="true">{isOpen ? "▾" : "▸"}</span>
            </button>
          ) : (
            <span className="var-fold" aria-hidden="true" />
          )}
          {top && g.nodeId && onFocusNode ? (
            <button type="button" className="var-key var-key-link mono" title={ft.varsFocus} onClick={() => onFocusNode(g.nodeId!)}>
              {key}
            </button>
          ) : (
            <span className="var-key mono">{key}</span>
          )}
          <span className="var-type" data-type={typeLabel}>
            {typeLabel}
          </span>
          <span className="var-val" data-type={secret ? "secret" : typeName(value)} title={secret ? ft.varsSecretMasked : undefined}>
            {full && clipped?.cut ? "" : preview(value, ft)}
          </span>
          {edited && <span className="var-edited">{ft.varsEdited}</span>}
          {clipped?.cut && (
            <button type="button" className="var-copy var-show btn-text" onClick={() => setShown((s) => flip(s, path))}>
              {full ? ft.varsShowLess : ft.varsShowAll}
            </button>
          )}
          {editable && (
            <button type="button" className="var-copy btn-text" aria-label={`${ft.varsEdit}: ${key}`} title={ft.varsEdit} onClick={() => startEdit(g, key, value, path)}>
              ✎
            </button>
          )}
          {ref && !secret && (
            <button type="button" className="var-copy btn-text" title={`{{${ref}}}`} aria-label={`${ft.varsCopy}: {{${ref}}}`} onClick={() => copy(ref)}>
              {copied === ref ? ft.varsCopied : "{{ }}"}
            </button>
          )}
        </div>
        {full && clipped?.cut && (
          <pre className="var-full" style={{ marginLeft: depth * 14 + 22 }}>
            {text}
          </pre>
        )}
        {editing?.path === path && (
          <div className="var-edit" style={{ marginLeft: depth * 14 + 22 }}>
            <textarea className="code-area" rows={4} spellCheck={false} autoFocus value={editing.text} onChange={(e) => setEditing({ ...editing, text: e.target.value })} aria-label={`${ft.varsEdit}: ${key}`} />
            <p className="field-hint">{ft.varsEditHint}</p>
            <div className="var-edit-actions">
              <button type="button" className="btn btn-primary" onClick={applyEdit}>
                {ft.varsApply}
              </button>
              <button type="button" className="btn-text" onClick={() => setEditing(null)}>
                {ft.varsCancel}
              </button>
              {edited && (
                <button
                  type="button"
                  className="btn-text"
                  onClick={() => {
                    onOverrides?.(setOverride(overrides, g.id, key, undefined));
                    setEditing(null);
                  }}
                >
                  {ft.varsReset}
                </button>
              )}
            </div>
          </div>
        )}
        {branch && isOpen && (
          <ul className="var-tree">
            {entries.map(([k, x]) => row(g, k, x, `${path}.${k}`, ref && SEG.test(k) ? `${ref}.${k}` : null, depth + 1))}
            {total > entries.length && <li className="muted var-more">… {total - entries.length}</li>}
          </ul>
        )}
      </li>
    );
  };

  const hasEdits = Object.keys(overrides).length > 0;
  return (
    <section className="vars">
      <div className="vars-bar">
        <label className="field vars-at">
          <span className="field-label">{ft.varsAt}</span>
          <select value={at} onChange={(e) => setAt(e.target.value)}>
            <option value="">{ft.varsAll}</option>
            {stepGroups.map((g) => (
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
              setClosed(new Set(["sys", "env"]));
            }}
          >
            {ft.varsCollapseAll}
          </button>
          {(onClear || hasEdits) && (
            <button
              type="button"
              className="btn-text vars-clear"
              title={ft.varsClearTitle}
              disabled={view.live}
              onClick={() => {
                setEditing(null);
                setFulls({});
                onOverrides?.({});
                onClear?.();
              }}
            >
              {ft.varsClear}
            </button>
          )}
        </div>
        <p className="field-hint vars-note" aria-live="polite">
          {view.live ? ft.varsLive : runId ? ft.varsFromRun(runId) : ""}
        </p>
      </div>
      <ul className="var-tree var-groups">
        {visible.map((g) => {
          const isOpen = !closed.has(g.id);
          const values = valuesOf(g);
          const keys = Object.keys(values);
          const f = g.cutRunId ? fulls[g.cutRunId] : undefined;
          const loaded = f !== undefined && typeof f === "object";
          return (
            <li key={g.id} className="var-group" data-running={g.running || undefined}>
              <div className="var-head-row">
                <button type="button" className="var-head" aria-expanded={isOpen} onClick={() => setClosed((cur) => flip(cur, g.id))}>
                  <span className="var-fold" aria-hidden="true">
                    {isOpen ? "▾" : "▸"}
                  </span>
                  {g.kind === "node" && (
                    <span className="trace-glyph">
                      <Glyph type={g.type} />
                    </span>
                  )}
                  <span className="var-title">{g.type === "start" ? `${g.title} · ${ft.varsStart}` : g.title}</span>
                  {g.kind === "node" && <span className="muted mono">{g.id}</span>}
                  {g.passes > 1 && <span className="muted var-pass">{ft.varsIter(g.passes, g.passes)}</span>}
                  {g.running && <span className="muted var-pass">{ft.varsRunning}</span>}
                </button>
                {g.nodeId && onFocusNode && (
                  <button type="button" className="btn-text var-locate" title={ft.varsFocus} aria-label={`${ft.varsFocus}: ${g.title}`} onClick={() => onFocusNode(g.nodeId!)}>
                    ◎
                  </button>
                )}
              </div>
              {isOpen && (
                <ul className="var-tree">
                  {keys.length === 0 && !g.running && <li className="muted var-more">{ft.varsNoOutputs}</li>}
                  {keys.map((k) => row(g, k, values[k], `${g.id}.${k}`, SEG.test(k) ? `${g.id}.${k}` : null, 0))}
                  {g.cutRunId && (
                    <li className="var-cut">
                      {!loaded && <p className="muted trace-note">{g.overLimit ? ft.varsOverNote(formatBytes(g.cutSize ?? 0)) : ft.varsCutNote(formatBytes(g.cutSize ?? 0))}</p>}
                      {f === "error" && <p className="form-error">{ft.varsFullFailed}</p>}
                      <div className="trace-actions">
                        {!g.overLimit && !loaded && (
                          <button type="button" className="btn-text" disabled={f === "loading"} onClick={() => loadFull(g)}>
                            {f === "loading" ? ft.varsLoadingFull : ft.varsLoadFull}
                          </button>
                        )}
                        {loaded && (
                          <button type="button" className="btn-text" onClick={() => download(g)}>
                            {ft.varsDownload}
                          </button>
                        )}
                      </div>
                    </li>
                  )}
                </ul>
              )}
            </li>
          );
        })}
      </ul>
    </section>
  );
}
