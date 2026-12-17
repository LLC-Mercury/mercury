import { AnimatePresence, m } from "motion/react";
import { useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { ApiError, api, type Flow, type FlowGraph, type FlowRunDetail, type FlowRunResult, type FlowRunSummary, type NodeRun } from "../api";
import { codeText, errorText } from "../errors";
import { useI18n } from "../i18n";
import { fmtMs, Glyph } from "./NodeCard";
import { useFlowText, type FlowText } from "./strings";
import { setQuery as setAddressQuery, useSearch } from "../router";
import { VarInspector } from "./VarInspector";
import type { Overrides } from "./varModel";
import { withDefaults } from "./runModel";
import { OpenWaits, RunWaits } from "./Waits";

type InputDef = { name: string; label: string; type: string; required: boolean; options?: string[]; default?: string };
type Turn = { query: string; answer: string; status: string; error?: string; runId?: string };

export type RunView = { nodes: NodeRun[]; result?: FlowRunResult | FlowRunDetail; live: boolean };

export function RunPanel(props: {
  orbitId: string;
  flow: Flow;
  graph: FlowGraph;
  blocked: boolean;
  beforeRun: () => Promise<boolean>;
  view: RunView;
  onView: (v: RunView | ((v: RunView) => RunView)) => void;
  onFocusNode: (id: string) => void;
  /** Editors may answer a «Ждать человека» form from here. */
  canRespond?: boolean;
  /** Values changed in the variable inspector, for single-step runs. */
  overrides?: Overrides;
  onOverrides?: (next: Overrides) => void;
  onClearVars?: () => void;
}) {
  const { orbitId, flow, graph, blocked, beforeRun, view, onView, onFocusNode, canRespond = false, overrides, onOverrides, onClearVars } = props;
  const ft = useFlowText();
  const { t } = useI18n();
  // The open tab and the run opened in the history are in the address (?panel=history&run=...),
  // so a reload or a shared link keeps them.
  const search = useSearch();
  const panel = search.get("panel");
  const tab: "run" | "history" | "vars" = panel === "history" || panel === "vars" ? panel : "run";
  const setTab = (next: "run" | "history" | "vars") => setAddressQuery({ panel: next === "run" ? null : next, run: null }, { replace: true });
  const [values, setValues] = useState<Record<string, unknown>>({});
  const [runId, setRunId] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [turns, setTurns] = useState<Turn[]>([]);
  const [conv, setConv] = useState("");
  const [query, setQuery] = useState("");
  const abort = useRef<AbortController | null>(null);
  const start = graph.nodes.find((n) => n.type === "start" && !n.parent);
  const fields = (Array.isArray(start?.data.inputs) ? start!.data.inputs : []) as InputDef[];
  const running = view.live;
  // The start form shows the defaults the server would apply, so the run matches what is on screen.
  const defaultsKey = JSON.stringify(fields.map((f) => [f.name, f.type, f.default ?? "", f.options ?? []]));
  useEffect(() => {
    setValues((cur) => withDefaults(fields, cur));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [defaultsKey]);

  useEffect(() => () => abort.current?.abort(), []);

  // A run that waits for a person carries on without this stream: follow it by asking for
  // its trace. Right after an answer given here every 2 s, otherwise every 10 s, so an
  // answer from the email or the link shows up too. Stops once the run has finished.
  const [answered, setAnswered] = useState<{ runId: string; nodeId: string } | null>(null);
  const [pollTick, setPollTick] = useState(0);
  const shown = view.result;
  const shownId = shown ? ("run_id" in shown ? shown.run_id : shown.id) : "";
  const shownStatus = shown?.status ?? "";
  useEffect(() => {
    if (view.live || !shownId || flow.kind !== "flow" || (shownStatus !== "waiting" && shownStatus !== "running")) return;
    const fast =
      shownStatus === "running" || (answered?.runId === shownId && view.nodes.some((n) => n.node_id === answered.nodeId && n.status === "waiting"));
    let live = true;
    const timer = window.setTimeout(async () => {
      try {
        const d = await api.flowRun(orbitId, flow.id, shownId);
        if (!live) return;
        onView((v) => {
          const cur = v.result;
          if (v.live || !cur || ("run_id" in cur ? cur.run_id : cur.id) !== shownId) return v;
          return { nodes: d.nodes, result: { ...d, waits: d.waits ?? cur.waits }, live: false };
        });
      } catch {
        if (live) setPollTick((x) => x + 1);
      }
    }, fast ? 2000 : 10000);
    return () => {
      live = false;
      window.clearTimeout(timer);
    };
  }, [view, answered, pollTick, shownId, shownStatus, orbitId, flow.id, flow.kind, onView]);

  const waitsHere =
    flow.kind === "flow" && shown && shownStatus === "waiting" ? (
      <RunWaits
        orbitId={orbitId}
        flowId={flow.id}
        graph={graph}
        canRespond={canRespond}
        runId={shownId}
        status={shownStatus}
        nodes={view.nodes}
        waits={shown.waits}
        onAnswered={(w) => setAnswered({ runId: shownId, nodeId: w.node_id })}
      />
    ) : null;

  // Ctrl+Enter starts a run of a flow from anywhere in the editor.
  const runRef = useRef(run);
  runRef.current = run;
  useEffect(() => {
    if (flow.kind !== "flow") return;
    const onKey = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.key === "Enter" && !e.repeat) {
        e.preventDefault();
        if (!view.live && !blocked) runRef.current();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [flow.kind, view.live, blocked]);

  async function run(q?: string) {
    setError(null);
    if (!(await beforeRun())) {
      setError(ft.fixFirst);
      return;
    }
    const ctrl = new AbortController();
    abort.current = ctrl;
    setAnswered(null);
    onView({ nodes: [], live: true });
    if (flow.kind === "chat") setTurns((ts) => [...ts, { query: q ?? "", answer: "", status: "running" }]);
    const patchTurn = (p: Partial<Turn>) =>
      setTurns((ts) => ts.map((x, i) => (i === ts.length - 1 ? { ...x, ...p, answer: p.answer !== undefined ? p.answer : x.answer } : x)));
    try {
      await api.runFlow(
        orbitId,
        flow.id,
        flow.kind === "chat" ? { query: q, conversation_id: conv || undefined, inputs: values } : { inputs: values },
        {
          start: (id, c) => {
            setRunId(id);
            if (c) setConv(c);
            if (flow.kind === "chat") patchTurn({ runId: id });
          },
          node: (n) =>
            onView((v) => {
              const i = v.nodes.findIndex((x) => x.id === n.id || (x.node_id === n.node_id && x.iteration === n.iteration && x.status === "running" && x.attempt === n.attempt));
              const nodes = i >= 0 ? v.nodes.map((x, j) => (j === i ? n : x)) : [...v.nodes, n];
              return { ...v, nodes };
            }),
          delta: (d) => setTurns((ts) => ts.map((x, i) => (i === ts.length - 1 ? { ...x, answer: x.answer + d } : x))),
          done: (r) => {
            onView((v) => ({ ...v, result: r, live: false }));
            if (flow.kind === "chat") patchTurn({ status: r.status, error: r.error, answer: r.answer ?? undefined });
          },
          error: (code, message) => {
            setError(codeText(t, code, message));
            onView((v) => ({ ...v, live: false }));
          },
        },
        ctrl.signal,
      );
    } catch (e) {
      if ((e as Error).name !== "AbortError") setError(errorText(t, e));
      if (flow.kind === "chat") setTurns((ts) => ts.filter((x, i) => i < ts.length - 1 || x.runId));
    } finally {
      onView((v) => ({ ...v, live: false }));
      setRunId(null);
    }
  }

  const stop = () => {
    if (runId) api.stopFlowRun(orbitId, flow.id, runId).catch(() => abort.current?.abort());
    else abort.current?.abort();
  };

  const submitFlow = (e: FormEvent) => {
    e.preventDefault();
    if (!running) run();
  };
  const submitChat = (e: FormEvent) => {
    e.preventDefault();
    const q = query.trim();
    if (!q || running) return;
    setQuery("");
    run(q);
  };

  return (
    <div className="run-panel">
      <div className="segmented run-tabs" role="tablist">
        <button role="tab" aria-selected={tab === "run"} onClick={() => setTab("run")}>
          {ft.testTab}
        </button>
        <button role="tab" aria-selected={tab === "history"} onClick={() => setTab("history")}>
          {ft.historyTab}
        </button>
        <button role="tab" aria-selected={tab === "vars"} onClick={() => setTab("vars")}>
          {ft.varsTab}
        </button>
      </div>

      {flow.kind === "flow" && (
        <OpenWaits orbitId={orbitId} flowId={flow.id} graph={graph} canRespond={canRespond} exclude={shownId} refresh={`${shownId}:${shownStatus}:${view.live}`} />
      )}

      {tab === "vars" ? (
        <VarInspector
          orbitId={orbitId}
          flow={flow}
          graph={graph}
          view={view}
          onFocusNode={onFocusNode}
          overrides={overrides}
          onOverrides={onOverrides}
          onClear={onClearVars}
          canEdit={canRespond}
        />
      ) : tab === "history" ? (
        <History
          orbitId={orbitId}
          flowId={flow.id}
          ft={ft}
          runId={search.get("run")}
          onSelect={(id) => setAddressQuery({ panel: "history", run: id }, { replace: true })}
          onOpen={(d) => onView({ nodes: d.nodes, result: d, live: false })}
          view={view}
          onFocusNode={onFocusNode}
          extra={waitsHere}
        />
      ) : (
        <>
          {flow.kind === "flow" ? (
            <form className="run-form" onSubmit={submitFlow}>
              <h3>{ft.inputs}</h3>
              {fields.length === 0 && <p className="muted">{ft.noInputs}</p>}
              {fields.map((f) => (
                <InputControl key={f.name} f={f} value={values[f.name]} onChange={(v) => setValues((x) => ({ ...x, [f.name]: v }))} />
              ))}
              <div className="run-actions">
                {running ? (
                  <button type="button" className="btn btn-quiet" onClick={stop}>
                    {ft.stop}
                  </button>
                ) : (
                  <>
                    <button type="submit" className="btn btn-primary" disabled={blocked} aria-keyshortcuts="Control+Enter">
                      {ft.run}
                    </button>
                    <span className="muted run-hint">{blocked ? ft.fixFirst : "Ctrl+Enter"}</span>
                  </>
                )}
              </div>
            </form>
          ) : (
            <div className="run-chat">
              {fields.length > 0 && (
                <details className="run-chat-inputs">
                  <summary>{ft.inputs}</summary>
                  {fields.map((f) => (
                    <InputControl key={f.name} f={f} value={values[f.name]} onChange={(v) => setValues((x) => ({ ...x, [f.name]: v }))} />
                  ))}
                </details>
              )}
              <div className="run-chat-log" aria-live="polite">
                {turns.length === 0 && <p className="muted">{ft.chatEmpty}</p>}
                {turns.map((tn, i) => (
                  <div key={i} className="run-turn">
                    <p className="run-q">{tn.query}</p>
                    <div className="run-a" data-status={tn.status}>
                      {tn.answer || (tn.status === "running" ? <span className="typing" aria-label={ft.running} /> : null)}
                      {tn.error && <p className="form-error">{tn.error}</p>}
                    </div>
                  </div>
                ))}
              </div>
              <form className="run-chat-box" onSubmit={submitChat}>
                <textarea
                  rows={2}
                  aria-label={ft.ask}
                  placeholder={ft.ask}
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === "Enter" && !e.shiftKey) {
                      e.preventDefault();
                      submitChat(e);
                    }
                  }}
                />
                {running ? (
                  <button type="button" className="btn btn-quiet" onClick={stop}>
                    {ft.stop}
                  </button>
                ) : (
                  <button type="submit" className="btn btn-primary" disabled={blocked || !query.trim()}>
                    {ft.send}
                  </button>
                )}
              </form>
              {conv && !running && (
                <button
                  type="button"
                  className="btn-text"
                  onClick={() => {
                    setConv("");
                    setTurns([]);
                    onView({ nodes: [], live: false });
                  }}
                >
                  {ft.newChat}
                </button>
              )}
            </div>
          )}
          {error && (
            <p className="form-error" role="alert">
              {error}
            </p>
          )}
          <RunResult view={view} kind={flow.kind} ft={ft} />
          {waitsHere}
          <Trace orbitId={orbitId} flowId={flow.id} runId={shownId} nodes={view.nodes} ft={ft} onFocusNode={onFocusNode} />
        </>
      )}
    </div>
  );
}

function InputControl({ f, value, onChange }: { f: InputDef; value: unknown; onChange: (v: unknown) => void }) {
  const label = (
    <span className="field-label">
      {f.label || f.name}
      {f.required ? " *" : ""}
    </span>
  );
  const s = value === undefined || value === null ? "" : String(value);
  switch (f.type) {
    case "paragraph":
    case "json":
      return (
        <label className="field">
          {label}
          <textarea rows={f.type === "json" ? 4 : 3} className={f.type === "json" ? "code-area" : ""} value={s} onChange={(e) => onChange(e.target.value)} />
        </label>
      );
    case "number":
      return (
        <label className="field">
          {label}
          <input type="number" value={s} onChange={(e) => onChange(e.target.value === "" ? undefined : Number(e.target.value))} />
        </label>
      );
    case "checkbox":
      return (
        <label className="check">
          <input type="checkbox" checked={Boolean(value)} onChange={(e) => onChange(e.target.checked)} />
          {f.label || f.name}
        </label>
      );
    case "select":
      return (
        <label className="field">
          {label}
          <select value={s} onChange={(e) => onChange(e.target.value)}>
            <option value="">—</option>
            {(f.options ?? []).filter(Boolean).map((o) => (
              <option key={o}>{o}</option>
            ))}
          </select>
        </label>
      );
  }
  return (
    <label className="field">
      {label}
      <input value={s} onChange={(e) => onChange(e.target.value)} />
    </label>
  );
}

function RunResult({ view, kind, ft }: { view: RunView; kind: string; ft: FlowText }) {
  const { t } = useI18n();
  const r = view.result;
  if (!r) return null;
  const outputs = r.outputs ?? {};
  const code = "error_code" in r ? r.error_code : undefined;
  // Limits are explained in full; for a failed step its own message follows.
  const own = code ? ft.runError[code] : undefined;
  const known = own ?? (code ? (t.errors as Record<string, string>)[code] : undefined);
  const err = !r.error ? "" : own && code !== "node_failed" ? own : known && known !== r.error ? `${known} ${r.error}` : r.error;
  const tokensIn = "usage" in r ? r.usage.input_tokens : r.tokens_in;
  const tokensOut = "usage" in r ? r.usage.output_tokens : r.tokens_out;
  const id = "run_id" in r ? r.run_id : r.id;
  return (
    <m.section className="run-result" data-status={r.status} key={id} initial={{ opacity: 0, y: 6 }} animate={{ opacity: 1, y: 0 }}>
      <div className="run-result-head">
        <span className="run-status" data-status={r.status}>
          {ft.status[r.status] ?? r.status}
        </span>
        <span className="muted">
          {fmtMs(r.elapsed_ms)}, {ft.steps(r.steps)}
          {tokensIn + tokensOut > 0 ? `, ${ft.tokens(tokensIn, tokensOut)}` : ""}
          {r.cost != null && r.cost > 0 ? `, $${r.cost.toFixed(4)}` : ""}
        </span>
      </div>
      {err && <p className="form-error">{err}</p>}
      {kind === "flow" && Object.keys(outputs).length > 0 && (
        <>
          <h3>{ft.result}</h3>
          <JsonView value={outputs} />
        </>
      )}
      {kind === "chat" && "answer" in r && r.answer && "nodes" in r && (
        <>
          <h3>{ft.answer}</h3>
          <p className="run-answer">{r.answer}</p>
        </>
      )}
    </m.section>
  );
}

function fmtBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1 << 20) return `${(n / 1024).toFixed(n < 10240 ? 1 : 0)} KB`;
  return `${(n / (1 << 20)).toFixed(1)} MB`;
}

/** A step's outputs. A big one is only a preview in the trace; the whole JSON is fetched on request. */
function StepOutputs(props: { orbitId: string; flowId: string; runId: string; n: NodeRun; ft: FlowText }) {
  const { orbitId, flowId, runId, n, ft } = props;
  const { t } = useI18n();
  const [full, setFull] = useState<{ value: unknown; text: string } | null>(null);
  const [state, setState] = useState<"idle" | "loading" | "gone" | "error">("idle");
  const [err, setErr] = useState("");
  const out = n.outputs ?? {};
  const cut = out._truncated === true;
  const over = out._over_limit === true;
  const size = typeof out._size === "number" ? out._size : (n.outputs_size ?? 0);

  async function load() {
    if (full) return full;
    setState("loading");
    try {
      const value = await api.flowNodeOutputs(orbitId, flowId, runId, n.id);
      const f = { value, text: JSON.stringify(value, null, 2) };
      setFull(f);
      setState("idle");
      return f;
    } catch (e) {
      const missing = e instanceof ApiError && e.status === 404;
      setState(missing ? "gone" : "error");
      if (!missing) setErr(errorText(t, e));
      return null;
    }
  }
  async function download() {
    const f = await load();
    if (!f) return;
    const url = URL.createObjectURL(new Blob([f.text], { type: "application/json" }));
    const a = document.createElement("a");
    a.href = url;
    a.download = `${n.node_id}-${n.id.slice(-6)}.json`;
    a.click();
    URL.revokeObjectURL(url);
  }

  if (!cut) return <JsonView value={out} />;
  if (full) {
    return (
      <>
        {full.text.length > 300_000 ? <pre className="json-view">{full.text}</pre> : <JsonView value={full.value} />}
        <div className="trace-actions">
          <button className="btn-text" onClick={() => setFull(null)}>
            {ft.outputHide}
          </button>
          <button className="btn-text" onClick={download}>
            {ft.outputDownload}
          </button>
        </div>
      </>
    );
  }
  return (
    <>
      <JsonView value={{ ...out, _truncated: undefined, _size: undefined, _preview: undefined, preview: out._preview }} />
      <p className="muted trace-note">{over ? ft.outputOver(fmtBytes(typeof out._limit === "number" ? out._limit : 16 << 20)) : ft.outputPreview(fmtBytes(size))}</p>
      {!over && (
        <div className="trace-actions">
          <button className="btn-text" onClick={load} disabled={state === "loading"}>
            {state === "loading" ? ft.outputLoading : ft.outputFull}
          </button>
          <button className="btn-text" onClick={download} disabled={state === "loading"}>
            {ft.outputDownload}
          </button>
        </div>
      )}
      {state === "gone" && <p className="form-error">{ft.outputGone}</p>}
      {state === "error" && <p className="form-error">{err}</p>}
    </>
  );
}

function Trace({
  orbitId,
  flowId,
  runId,
  nodes,
  ft,
  onFocusNode,
}: {
  orbitId: string;
  flowId: string;
  runId: string;
  nodes: NodeRun[];
  ft: FlowText;
  onFocusNode: (id: string) => void;
}) {
  const [open, setOpen] = useState<string | null>(null);
  if (nodes.length === 0) return <p className="muted trace-empty">{ft.traceEmpty}</p>;
  // Rows come in the order steps started; a loop's iterations sit under it.
  const under = (id: string): NodeRun[] =>
    nodes
      .filter((n) => (n.parent ?? "") === id)
      .sort((a, b) => (a.iteration ?? 0) - (b.iteration ?? 0))
      .flatMap((n) => (n.node_type === "loop" ? [n, ...under(n.node_id)] : [n]));
  const placed = under("");
  const sorted = placed.length === nodes.length ? placed : [...placed, ...nodes.filter((n) => !placed.includes(n))];
  return (
    <section className="trace">
      <h3>{ft.trace}</h3>
      <ol>
        <AnimatePresence initial={false}>
          {sorted.map((n) => (
            <m.li key={n.id} layout initial={{ opacity: 0 }} animate={{ opacity: 1 }} data-status={n.status} data-inner={n.parent ? "" : undefined}>
              <button
                className="trace-row"
                aria-expanded={open === n.id}
                onClick={() => {
                  setOpen(open === n.id ? null : n.id);
                  onFocusNode(n.node_id);
                }}
              >
                <span className="trace-glyph">
                  <Glyph type={n.node_type} />
                </span>
                <span className="trace-title">
                  {n.title || n.node_id}
                  {n.iteration != null && <span className="muted"> · {ft.iteration(n.iteration)}</span>}
                  {n.attempt > 1 && <span className="muted"> · {ft.attempt(n.attempt)}</span>}
                </span>
                <span className="trace-status" data-status={n.status}>
                  {n.status === "running" ? <span className="node-run-spin" aria-hidden="true" /> : ft.status[n.status]}
                  {n.status === "waiting" && <span className="wait-dot" aria-hidden="true" />}
                </span>
                <span className="muted trace-ms">{n.status !== "running" && n.status !== "skipped" && n.status !== "waiting" ? fmtMs(n.ms) : ""}</span>
              </button>
              {open === n.id && (
                <div className="trace-body">
                  {n.error && <p className="form-error">{n.error}</p>}
                  {(n.tokens_in ?? 0) + (n.tokens_out ?? 0) > 0 && <p className="muted">{ft.tokens(n.tokens_in ?? 0, n.tokens_out ?? 0)}</p>}
                  {n.inputs && Object.keys(n.inputs).length > 0 && (
                    <>
                      <h4>{ft.inputsLabel}</h4>
                      <JsonView value={n.inputs} />
                    </>
                  )}
                  {n.outputs && Object.keys(n.outputs).length > 0 && (
                    <>
                      <h4>{ft.outputsLabel}</h4>
                      <StepOutputs orbitId={orbitId} flowId={flowId} runId={runId} n={n} ft={ft} />
                    </>
                  )}
                  {n.logs && (
                    <>
                      <h4>{ft.logs}</h4>
                      <pre className="json-view">{n.logs}</pre>
                    </>
                  )}
                </div>
              )}
            </m.li>
          ))}
        </AnimatePresence>
      </ol>
    </section>
  );
}

function History(props: {
  orbitId: string;
  flowId: string;
  ft: FlowText;
  view: RunView;
  /** The run named in the URL, if any. */
  runId: string | null;
  onSelect: (id: string) => void;
  onOpen: (d: FlowRunDetail) => void;
  onFocusNode: (id: string) => void;
  extra?: ReactNode;
}) {
  const { orbitId, flowId, ft, view, runId: current, onSelect, onOpen, onFocusNode, extra } = props;
  const { t, lang } = useI18n();
  const [runs, setRuns] = useState<FlowRunSummary[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [openError, setOpenError] = useState<string | null>(null);
  const when = new Intl.DateTimeFormat(lang, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
  useEffect(() => {
    api.flowRuns(orbitId, flowId).then(setRuns, (e) => setError(errorText(t, e)));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbitId, flowId]);
  // A run named in the URL opens whether it came from a click, a reload or a shared link.
  useEffect(() => {
    setOpenError(null);
    if (!current) return;
    let live = true;
    api.flowRun(orbitId, flowId, current).then(
      (d) => live && onOpen(d),
      (e) => live && setOpenError(errorText(t, e)),
    );
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbitId, flowId, current]);
  if (error) return <p className="form-error">{error}</p>;
  if (!runs) return <p className="muted" aria-busy="true" />;
  if (runs.length === 0)
    return (
      <>
        {openError && <p className="form-error">{openError}</p>}
        <p className="muted">{ft.historyEmpty}</p>
      </>
    );
  return (
    <>
      <ul className="history">
        {runs.map((r) => (
          <li key={r.id}>
            <button
              className="history-row"
              aria-current={current === r.id || undefined}
              onClick={() => onSelect(r.id)}
            >
              <span className="run-status" data-status={r.status}>
                {ft.status[r.status] ?? r.status}
              </span>
              <span className="history-text">
                {r.query || when.format(new Date(r.created_at))}
                <span className="muted">
                  {r.query ? `${when.format(new Date(r.created_at))}, ` : ""}
                  {ft.source[r.source] ?? r.source}
                  {r.version ? `, v${r.version}` : ""}, {fmtMs(r.elapsed_ms)}
                </span>
              </span>
            </button>
          </li>
        ))}
      </ul>
      {openError && <p className="form-error">{openError}</p>}
      {current && view.result && ("run_id" in view.result ? view.result.run_id : view.result.id) === current && (
        <>
          <RunResult view={view} kind={view.result && "answer" in view.result && view.result.answer ? "chat" : "flow"} ft={ft} />
          {extra}
          <Trace
            orbitId={orbitId}
            flowId={flowId}
            runId={"run_id" in view.result ? view.result.run_id : view.result.id}
            nodes={view.nodes}
            ft={ft}
            onFocusNode={onFocusNode}
          />
        </>
      )}
    </>
  );
}

/** Pretty JSON with light colouring; long values fold. */
export function JsonView({ value }: { value: unknown }) {
  const text = JSON.stringify(value, null, 2) ?? "null";
  const html = text
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/("(?:\\.|[^"\\])*")(\s*:)?|\b(true|false|null)\b|-?\d+(?:\.\d+)?(?:e[+-]?\d+)?/g, (m, str, colon, lit) => {
      if (str) return colon ? `<span class="j-key">${str}</span>${colon}` : `<span class="j-str">${str}</span>`;
      if (lit) return `<span class="j-lit">${m}</span>`;
      return `<span class="j-num">${m}</span>`;
    });
  return <pre className="json-view" dangerouslySetInnerHTML={{ __html: html }} />;
}
