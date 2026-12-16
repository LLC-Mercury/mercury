import { m } from "motion/react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { api, type FlowGraph, type FlowKind, type FlowNode, type FlowStepResult, type NodeRun } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { fmtMs } from "./NodeCard";
import { JsonView, type RunView } from "./RunPanel";
import { useFlowText } from "./strings";
import type { Overrides } from "./varModel";

/** Steps that only mean something inside a whole run. */
export const NOT_RUNNABLE = new Set(["start", "end", "human", "loop"]);

const REF = /\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\./g;

/** The ids of the nodes (and "sys") a step's settings refer to with {{id.field}}. */
export function referencedIds(node: FlowNode): string[] {
  const found = new Set<string>();
  const walk = (v: unknown) => {
    if (typeof v === "string") {
      for (const mt of v.matchAll(REF)) found.add(mt[1]);
    } else if (Array.isArray(v)) v.forEach(walk);
    else if (v && typeof v === "object") Object.values(v).forEach(walk);
  };
  walk(node.data);
  found.delete(node.id);
  return [...found];
}

type Source = { id: string; query: string; nodes: NodeRun[]; inputs?: Record<string, unknown> };

/** The outputs a node had in a run: the last time it finished (a loop's last pass). */
function outputsIn(src: Source, id: string): Record<string, unknown> | undefined {
  for (let i = src.nodes.length - 1; i >= 0; i--) {
    const n = src.nodes[i];
    if (n.node_id === id && (n.status === "succeeded" || n.status === "failed") && n.outputs && Object.keys(n.outputs).length > 0) return n.outputs;
  }
  if (id === "start" || src.nodes.some((n) => n.node_id === id && n.node_type === "start")) return src.inputs;
  return undefined;
}

/** Run one step alone with values of the other steps, taken from the last test run and editable. */
export function StepRun(props: {
  orbitId: string;
  flowId: string;
  kind: FlowKind;
  graph: FlowGraph;
  node: FlowNode;
  view: RunView;
  beforeRun: () => Promise<boolean>;
  /** Values changed in the variable inspector; they replace the run's values here. */
  overrides?: Overrides;
}) {
  const { orbitId, flowId, kind, graph, node, view, beforeRun, overrides } = props;
  const ft = useFlowText();
  const { t } = useI18n();
  const ids = useMemo(() => referencedIds(node), [node]);
  const [text, setText] = useState<Record<string, string>>({});
  const [touched, setTouched] = useState<Set<string>>(new Set());
  const [source, setSource] = useState<Source | null | undefined>(undefined);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<FlowStepResult | null>(null);

  // The run to take values from: the one shown in the panel, or else the latest one.
  const shown = view.result;
  const shownId = shown ? ("run_id" in shown ? shown.run_id : shown.id) : "";
  useEffect(() => {
    if (view.live) return;
    if (shownId && view.nodes.length > 0) {
      const detail = shown && "inputs" in shown ? shown : undefined;
      setSource({ id: shownId, query: detail && "query" in detail ? (detail.query ?? "") : "", nodes: view.nodes, inputs: detail?.inputs });
      return;
    }
    let live = true;
    api
      .flowRuns(orbitId, flowId)
      .then((runs) => (runs.length ? api.flowRun(orbitId, flowId, runs[0].id) : null))
      .then((d) => {
        if (live) setSource(d ? { id: d.id, query: d.query ?? "", nodes: d.nodes, inputs: d.inputs } : null);
      })
      .catch(() => live && setSource(null));
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbitId, flowId, shownId, view.live, view.nodes.length]);

  const fill = useCallback(
    (all: boolean) => {
      setText((cur) => {
        const next = { ...cur };
        for (const id of ids) {
          if (!all && touched.has(id)) continue;
          let v: Record<string, unknown> | undefined = source ? outputsIn(source, id) : undefined;
          if (id === "sys") v = source?.query && kind === "chat" ? { query: source.query } : {};
          if (!v && graph.nodes.find((n) => n.id === id)?.type === "loop") v = { item: null, index: 0 };
          const changed = overrides?.[id];
          if (changed) v = { ...(v ?? {}), ...changed };
          next[id] = JSON.stringify(v ?? {}, null, 2);
        }
        return next;
      });
      if (all) setTouched(new Set());
    },
    [ids, source, touched, kind, graph.nodes, overrides],
  );
  useEffect(() => {
    if (source !== undefined) fill(false);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [source, ids.join(","), JSON.stringify(overrides ?? {})]);

  if (NOT_RUNNABLE.has(node.type)) return <p className="muted step-run-note">{ft.stepCantRun}</p>;

  const titleOf = (id: string) => (id === "sys" ? ft.stepSysOf : ft.stepValueOf(graph.nodes.find((n) => n.id === id)?.title || id));
  const inLoop = Boolean(node.parent);

  const run = async () => {
    setError(null);
    const values: Record<string, Record<string, unknown>> = {};
    for (const id of ids) {
      try {
        const v = JSON.parse(text[id] || "{}");
        if (!v || typeof v !== "object" || Array.isArray(v)) throw new Error("not an object");
        values[id] = v;
      } catch {
        setError(ft.stepBadJson(id));
        return;
      }
    }
    setBusy(true);
    try {
      if (!(await beforeRun())) {
        setError(ft.fixFirst);
        return;
      }
      setResult(await api.runFlowStep(orbitId, flowId, node.id, { values, query: kind === "chat" ? source?.query : undefined }));
    } catch (e) {
      setError(errorText(t, e));
    } finally {
      setBusy(false);
    }
  };

  const r = result && result.node_id === node.id ? result : null;
  return (
    <section className="panel-section step-run">
      <h3>{ft.runStepTitle}</h3>
      <p className="field-hint">
        {ft.runStepHint} {ft.runStepSaved}
      </p>
      {ids.length === 0 ? (
        <p className="muted">{ft.stepNoRefs}</p>
      ) : (
        <>
          <p className="field-hint">{source === undefined ? "" : source === null ? ft.stepNoRun : ft.stepFromRun(source.id)}</p>
          {inLoop && <p className="field-hint">{ft.stepLoopHint}</p>}
          {ids.map((id) => (
            <label className="field" key={id}>
              <span className="field-label">
                {titleOf(id)} <code className="mono">{id}</code>
              </span>
              <textarea
                className="code-area"
                rows={4}
                spellCheck={false}
                value={text[id] ?? ""}
                onChange={(e) => {
                  setText((x) => ({ ...x, [id]: e.target.value }));
                  setTouched((x) => new Set(x).add(id));
                }}
              />
            </label>
          ))}
          {source && (
            <button type="button" className="btn-text" onClick={() => fill(true)}>
              {ft.stepReload}
            </button>
          )}
        </>
      )}
      <div className="run-actions">
        <button type="button" className="btn btn-primary" onClick={run} disabled={busy}>
          {busy ? ft.stepRunning : ft.runStep}
        </button>
      </div>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {r && (
        <m.div className="run-result" data-status={r.status} key={`${r.node_id}-${r.elapsed_ms}-${r.status}`} initial={{ opacity: 0, y: 6 }} animate={{ opacity: 1, y: 0 }}>
          <div className="run-result-head">
            <span className="run-status" data-status={r.status}>
              {ft.status[r.status] ?? r.status}
            </span>
            <span className="muted">
              {fmtMs(r.elapsed_ms)}
              {(r.tokens_in ?? 0) + (r.tokens_out ?? 0) > 0 ? `, ${ft.tokens(r.tokens_in ?? 0, r.tokens_out ?? 0)}` : ""}
              {r.cost != null && r.cost > 0 ? `, $${r.cost.toFixed(4)}` : ""}
            </span>
          </div>
          {r.error && <p className="form-error">{r.error}</p>}
          {r.outputs && Object.keys(r.outputs).length > 0 && (
            <>
              <h4>{ft.outputsLabel}</h4>
              <JsonView value={r.outputs} />
            </>
          )}
          {r.inputs && Object.keys(r.inputs).length > 0 && (
            <>
              <h4>{ft.inputsLabel}</h4>
              <JsonView value={r.inputs} />
            </>
          )}
          {r.logs && (
            <>
              <h4>{ft.logs}</h4>
              <pre className="json-view">{r.logs}</pre>
            </>
          )}
        </m.div>
      )}
    </section>
  );
}
