import { AnimatePresence, m } from "motion/react";
import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { ApiError, refresh, type FlowRunResult } from "../api";
import { Droplet } from "../components/Droplet";
import { codeText, errorText } from "../errors";
import { useI18n } from "../i18n";
import { Chat, type Extras } from "../pages/Chat";
import { pageClient, type InputField, type PageClient, type PageInfo } from "./client";
import { parseCSV, saveText, toCSV, toRecords } from "./csv";
import { useLaunchText } from "./strings";

type State = { kind: "loading" } | { kind: "gone" } | { kind: "members" } | { kind: "ready"; page: PageInfo };

/** The page a published app's link opens: a chat, a writer or a flow's form. */
export function PublicApp({ code, embed }: { code: string; embed: boolean }) {
  const { t } = useI18n();
  const lt = useLaunchText();
  const client = useMemo(() => pageClient(code), [code]);
  const [state, setState] = useState<State>({ kind: "loading" });

  useEffect(() => {
    const load = async (retry: boolean): Promise<void> => {
      try {
        const page = await client.info();
        setState({ kind: "ready", page });
        document.title = page.site.title || page.name;
      } catch (e) {
        if (e instanceof ApiError && e.code === "members_only") {
          // A member signed in on this server has a session cookie: use it once.
          if (retry && (await refresh().catch(() => null))) return load(false);
          setState({ kind: "members" });
        } else setState({ kind: "gone" });
      }
    };
    load(true);
  }, [client]);

  if (state.kind === "loading") {
    return (
      <div className="splash" aria-busy="true">
        <Droplet size={72} />
      </div>
    );
  }
  if (state.kind !== "ready") {
    const members = state.kind === "members";
    return (
      <main className="public-gone">
        <Droplet size={72} />
        <h1>{members ? lt.membersOnly : t.chatUnavailable}</h1>
        <p className="muted">{members ? lt.membersOnlyHint : t.chatUnavailableHint}</p>
        {members && (
          <a className="btn btn-primary" href={`/?next=${encodeURIComponent(location.pathname + location.search)}`} target={embed ? "_blank" : undefined} rel="noreferrer">
            {lt.signIn}
          </a>
        )}
      </main>
    );
  }

  const { page } = state;
  const site = page.site;
  const title = site.title || page.name;
  const writer = page.kind === "assistant" && site.interface === "writer";
  const extras: Extras = {
    starters: site.starters,
    rate: site.feedback ? (id, r) => client.rate(id, r) : undefined,
    followUps: page.kind === "assistant" && site.follow_ups ? (id) => client.followUps(id) : undefined,
    readAloud: site.read_aloud,
  };

  return (
    <main className={`public-page ${embed ? "is-embed" : ""} ${page.kind === "flow" || writer ? "is-form" : ""}`} data-accent={site.accent}>
      <header className="public-head">
        {site.icon && (
          <span className="public-icon" aria-hidden="true">
            {site.icon}
          </span>
        )}
        <div className="public-title">
          <h1>{title}</h1>
          {site.description && <p className="muted">{site.description}</p>}
        </div>
        {embed && (
          <button className="btn-text public-close" aria-label={lt.close} onClick={() => window.parent.postMessage("mercury:close", "*")}>
            ×
          </button>
        )}
      </header>
      {page.kind === "flow" ? (
        <FlowForm client={client} fields={page.inputs ?? []} site={site} />
      ) : writer ? (
        <Writer client={client} variables={page.variables ?? []} site={site} />
      ) : (
        <Chat
          backend={page.kind === "chat_flow" ? client.flowChat : client.chat}
          scope={code}
          title=""
          greeting={page.greeting ?? ""}
          variables={page.kind === "assistant" ? (page.variables ?? []) : (page.inputs ?? []).map((f) => f.name)}
          ready
          extras={extras}
        />
      )}
      {site.branding && <p className="public-foot">{t.poweredBy}</p>}
    </main>
  );
}

type Site = PageInfo["site"];

/** Answer tools under a finished text: copy, rate, read aloud. */
function Tools({ text, id, rating, site, client, onRated }: { text: string; id: string; rating?: number; site: Site; client: PageClient; onRated: (r: number) => void }) {
  const lt = useLaunchText();
  const { t } = useI18n();
  const [copied, setCopied] = useState(false);
  const [speaking, setSpeaking] = useState(false);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => () => window.speechSynthesis?.cancel(), []);

  const rate = async (r: number) => {
    const v = rating === r ? 0 : r;
    onRated(v);
    try {
      await client.rate(id, v);
    } catch (e) {
      onRated(rating ?? 0);
      setError(errorText(t, e));
    }
  };
  return (
    <div className="chat-tools">
      <button
        className="chat-tool chat-tool-text"
        onClick={async () => {
          await navigator.clipboard?.writeText(text).catch(() => undefined);
          setCopied(true);
          window.setTimeout(() => setCopied(false), 1500);
        }}
      >
        {copied ? lt.copied : lt.copyAnswer}
      </button>
      {site.feedback && (
        <>
          <button className="chat-tool" aria-pressed={rating === 1} aria-label={lt.like} title={lt.like} onClick={() => rate(1)}>
            👍
          </button>
          <button className="chat-tool" aria-pressed={rating === -1} aria-label={lt.dislike} title={lt.dislike} onClick={() => rate(-1)}>
            👎
          </button>
        </>
      )}
      {site.read_aloud && "speechSynthesis" in window && (
        <button
          className="chat-tool chat-tool-text"
          aria-pressed={speaking}
          onClick={() => {
            const synth = window.speechSynthesis;
            synth.cancel();
            if (speaking) return setSpeaking(false);
            const u = new SpeechSynthesisUtterance(text);
            u.lang = /[а-яё]/i.test(text) ? "ru-RU" : "en-US";
            u.onend = u.onerror = () => setSpeaking(false);
            setSpeaking(true);
            synth.speak(u);
          }}
        >
          {speaking ? lt.stopReading : lt.readAloudButton}
        </button>
      )}
      {error && <span className="form-error">{error}</span>}
    </div>
  );
}

function Tabs({ mode, onMode }: { mode: "one" | "batch"; onMode: (m: "one" | "batch") => void }) {
  const lt = useLaunchText();
  return (
    <div className="tabs public-tabs" role="tablist">
      {(["one", "batch"] as const).map((id) => (
        <button key={id} role="tab" aria-selected={mode === id} onClick={() => onMode(id)}>
          {id === "one" ? lt.one : lt.batch}
          {mode === id && <m.span className="tab-rule" layoutId="public-tab-rule" transition={{ type: "spring", stiffness: 500, damping: 40 }} />}
        </button>
      ))}
    </div>
  );
}

type Written = { id: string; text: string; status: "streaming" | "done" | "stopped" | "error"; error?: string; rating?: number; annotated?: boolean };

/** Writer: a form and one finished text per request. Every request starts afresh. */
function Writer({ client, variables, site }: { client: PageClient; variables: string[]; site: Site }) {
  const lt = useLaunchText();
  const { t } = useI18n();
  const [mode, setMode] = useState<"one" | "batch">("one");
  const [values, setValues] = useState<Record<string, string>>({});
  const [request, setRequest] = useState("");
  const [out, setOut] = useState<Written | null>(null);
  const [ctrl, setCtrl] = useState<AbortController | null>(null);
  const [error, setError] = useState<string | null>(null);

  const write = (query: string, inputs: Record<string, string>, signal: AbortSignal, on: (w: Written) => void) => {
    let cur: Written = { id: "", text: "", status: "streaming" };
    const push = (patch: Partial<Written>) => on((cur = { ...cur, ...patch }));
    return client.chat
      .send(
        { query, inputs },
        {
          start: (_c, id) => push({ id }),
          delta: (d) => push({ text: cur.text + d }),
          end: (r) => push({ status: r.status, annotated: r.annotated }),
          error: (code, message) => push({ status: "error", error: codeText(t, code, message) }),
        },
        signal,
      )
      .then(() => cur);
  };

  async function submit(e?: FormEvent) {
    e?.preventDefault();
    if (!request.trim() || ctrl) return;
    const c = new AbortController();
    setCtrl(c);
    setError(null);
    setOut({ id: "", text: "", status: "streaming" });
    try {
      await write(request.trim(), values, c.signal, setOut);
    } catch (err) {
      if (c.signal.aborted) setOut((o) => (o ? { ...o, status: "stopped" } : o));
      else {
        setOut(null);
        setError(errorText(t, err));
      }
    } finally {
      setCtrl(null);
    }
  }

  const columns = [...variables, "query"];
  return (
    <div className="public-form">
      <Tabs mode={mode} onMode={setMode} />
      {mode === "one" ? (
        <div className="public-split">
          <form className="public-fields" onSubmit={submit}>
            {variables.map((v) => (
              <label key={v} className="field">
                <span className="field-label">{v}</span>
                <input value={values[v] ?? ""} maxLength={2000} onChange={(e) => setValues({ ...values, [v]: e.target.value })} />
              </label>
            ))}
            <label className="field">
              <span className="field-label">{lt.request}</span>
              <textarea
                value={request}
                rows={5}
                maxLength={20000}
                placeholder={lt.requestHint}
                onChange={(e) => setRequest(e.target.value)}
                onKeyDown={(e) => e.key === "Enter" && (e.ctrlKey || e.metaKey) && submit()}
              />
            </label>
            <div className="access-actions">
              {ctrl ? (
                <button type="button" className="btn btn-quiet" onClick={() => ctrl.abort()}>
                  {lt.stop}
                </button>
              ) : (
                <button className="btn btn-primary" disabled={!request.trim()}>
                  {out ? lt.regenerate : lt.generate}
                </button>
              )}
            </div>
            {error && (
              <p className="form-error" role="alert">
                {error}
              </p>
            )}
          </form>
          <section className="public-result" aria-live="polite" aria-label={lt.result}>
            <AnimatePresence mode="wait">
              {out ? (
                <m.div key={out.id || "new"} initial={{ opacity: 0, y: 8 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0 }}>
                  <div className={`chat-answer status-${out.status}`}>
                    {out.text}
                    {out.status === "streaming" && <span className="chat-bead" aria-label={out.text ? undefined : t.thinking} />}
                  </div>
                  {out.status === "error" && <p className="form-error">{out.error}</p>}
                  {out.status === "stopped" && <p className="chat-meta">{lt.stopped}</p>}
                  {out.status === "done" && out.id && (
                    <>
                      {out.annotated && <span className="chat-ready">{lt.readyMark}</span>}
                      <Tools text={out.text} id={out.id} rating={out.rating} site={site} client={client} onRated={(r) => setOut({ ...out, rating: r })} />
                    </>
                  )}
                </m.div>
              ) : (
                <m.p key="empty" className="public-placeholder" initial={{ opacity: 0 }} animate={{ opacity: 1 }}>
                  {lt.result}
                </m.p>
              )}
            </AnimatePresence>
          </section>
        </div>
      ) : (
        <Batch
          columns={columns}
          required={["query"]}
          run={async (row, signal) => {
            const inputs = Object.fromEntries(variables.map((v) => [v, row[v.toLowerCase()] ?? ""]));
            const w = await write(row.query ?? "", inputs, signal, () => undefined);
            return { status: w.status === "done" ? "succeeded" : w.status === "stopped" ? "stopped" : "failed", values: { answer: w.text, error: w.error ?? "" } };
          }}
        />
      )}
    </div>
  );
}

type StepMark = { id: string; title: string; status: string };

function inputValue(f: InputField, raw: unknown): unknown {
  if (f.type === "number") return raw === "" || raw === undefined ? undefined : Number(raw);
  if (f.type === "checkbox") return raw === true || raw === "true" || raw === "1" || raw === "да" || raw === "yes";
  if (f.type === "json") {
    if (typeof raw !== "string" || !raw.trim()) return undefined;
    return JSON.parse(raw);
  }
  return raw ?? "";
}

function show(v: unknown): string {
  if (typeof v === "string") return v;
  if (v === undefined || v === null) return "";
  return JSON.stringify(v, null, 2);
}

/** FlowForm: the flow's start form, the steps as they run, and the result. */
function FlowForm({ client, fields, site }: { client: PageClient; fields: InputField[]; site: Site }) {
  const lt = useLaunchText();
  const { t } = useI18n();
  const [mode, setMode] = useState<"one" | "batch">("one");
  const [values, setValues] = useState<Record<string, unknown>>({});
  const [steps, setSteps] = useState<StepMark[]>([]);
  const [result, setResult] = useState<(FlowRunResult & { rating?: number }) | null>(null);
  const [ctrl, setCtrl] = useState<AbortController | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [bad, setBad] = useState<string | null>(null);
  const runId = useRef("");

  const runOnce = (inputs: Record<string, unknown>, signal: AbortSignal, onStep?: (s: StepMark) => void) =>
    new Promise<FlowRunResult>((resolve, reject) => {
      let done: FlowRunResult | null = null;
      client
        .run(
          { inputs },
          {
            start: (id) => (runId.current = id),
            node: (title, status, id) => onStep?.({ id, title, status }),
            delta: () => undefined,
            done: (r) => (done = r),
            error: (code, message) => reject(new ApiError(0, code, message)),
          },
          signal,
        )
        .then(() => (done ? resolve(done) : reject(new ApiError(0, "unknown", "no result"))), reject);
    });

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (ctrl) return;
    const inputs: Record<string, unknown> = {};
    for (const f of fields) {
      try {
        const v = inputValue(f, values[f.name]);
        if (v !== undefined) inputs[f.name] = v;
      } catch {
        setBad(f.name);
        return;
      }
    }
    setBad(null);
    const c = new AbortController();
    setCtrl(c);
    setError(null);
    setResult(null);
    setSteps([]);
    try {
      const r = await runOnce(inputs, c.signal, (s) =>
        setSteps((list) => {
          const i = list.findIndex((x) => x.id === s.id);
          return i < 0 ? [...list, s] : list.map((x, k) => (k === i ? s : x));
        }),
      );
      setResult(r);
    } catch (err) {
      if (!c.signal.aborted) setError(errorText(t, err));
    } finally {
      setCtrl(null);
    }
  }

  const outputs = result ? Object.entries(result.outputs ?? {}) : [];
  const single = outputs.length === 1 ? show(outputs[0][1]) : null;

  return (
    <div className="public-form">
      <Tabs mode={mode} onMode={setMode} />
      {mode === "one" ? (
        <div className="public-split">
          <form className="public-fields" onSubmit={submit}>
            {fields.map((f) => (
              <Field key={f.name} f={f} value={values[f.name]} bad={bad === f.name} onChange={(v) => setValues({ ...values, [f.name]: v })} />
            ))}
            <div className="access-actions">
              {ctrl ? (
                <button
                  type="button"
                  className="btn btn-quiet"
                  onClick={() => {
                    if (runId.current) client.stop(runId.current).catch(() => undefined);
                    ctrl.abort();
                  }}
                >
                  {lt.stop}
                </button>
              ) : (
                <button className="btn btn-primary">{lt.runFlow}</button>
              )}
            </div>
            {error && (
              <p className="form-error" role="alert">
                {error}
              </p>
            )}
          </form>
          <section className="public-result" aria-live="polite" aria-label={lt.result}>
            {steps.length > 0 && (
              <ol className="public-steps">
                {steps.map((s) => (
                  <m.li key={s.id} data-status={s.status} initial={{ opacity: 0, x: -6 }} animate={{ opacity: 1, x: 0 }}>
                    <span className="public-step-dot" aria-hidden="true" />
                    {s.title}
                    <span className="muted"> {lt.status[s.status] ?? ""}</span>
                  </m.li>
                ))}
              </ol>
            )}
            {result && (
              <m.div initial={{ opacity: 0, y: 8 }} animate={{ opacity: 1, y: 0 }}>
                {result.status === "succeeded" ? (
                  single !== null ? (
                    <div className="chat-answer">{single}</div>
                  ) : (
                    <dl className="public-outputs">
                      {outputs.map(([k, v]) => (
                        <div key={k}>
                          <dt>{k}</dt>
                          <dd>{show(v)}</dd>
                        </div>
                      ))}
                    </dl>
                  )
                ) : (
                  <p className="form-error">{result.status === "stopped" ? lt.stopped : lt.failed}</p>
                )}
                <p className="chat-meta">
                  {lt.stepsDone(result.steps)}, {lt.ms(result.elapsed_ms)}
                </p>
                {result.status === "succeeded" && (
                  <Tools
                    text={single ?? outputs.map(([k, v]) => `${k}: ${show(v)}`).join("\n")}
                    id={result.run_id}
                    rating={result.rating}
                    site={site}
                    client={client}
                    onRated={(r) => setResult({ ...result, rating: r })}
                  />
                )}
              </m.div>
            )}
            {!result && steps.length === 0 && <p className="public-placeholder">{lt.result}</p>}
          </section>
        </div>
      ) : (
        <Batch
          columns={fields.map((f) => f.name)}
          required={fields.filter((f) => f.required).map((f) => f.name)}
          run={async (row, signal) => {
            const inputs: Record<string, unknown> = {};
            for (const f of fields) {
              const v = inputValue(f, row[f.name.toLowerCase()]);
              if (v !== undefined && v !== "") inputs[f.name] = v;
            }
            const r = await runOnce(inputs, signal);
            return { status: r.status, values: Object.fromEntries(Object.entries(r.outputs ?? {}).map(([k, v]) => [k, show(v)])) };
          }}
        />
      )}
    </div>
  );
}

function Field({ f, value, bad, onChange }: { f: InputField; value: unknown; bad: boolean; onChange: (v: unknown) => void }) {
  const label = (
    <span className="field-label">
      {f.label || f.name}
      {f.required && <span aria-hidden="true"> *</span>}
    </span>
  );
  if (f.type === "checkbox") {
    return (
      <label className="check">
        <input type="checkbox" checked={value === true} onChange={(e) => onChange(e.target.checked)} />
        {f.label || f.name}
      </label>
    );
  }
  return (
    <label className="field">
      {label}
      {f.type === "select" ? (
        <select value={String(value ?? "")} required={f.required} onChange={(e) => onChange(e.target.value)}>
          <option value="" />
          {(f.options ?? []).map((o) => (
            <option key={o} value={o}>
              {o}
            </option>
          ))}
        </select>
      ) : f.type === "paragraph" || f.type === "json" ? (
        <textarea
          value={String(value ?? "")}
          rows={f.type === "json" ? 5 : 4}
          required={f.required}
          maxLength={f.max_length || undefined}
          aria-invalid={bad}
          spellCheck={f.type !== "json"}
          onChange={(e) => onChange(e.target.value)}
        />
      ) : (
        <input
          type={f.type === "number" ? "number" : "text"}
          value={String(value ?? "")}
          required={f.required}
          maxLength={f.max_length || undefined}
          onChange={(e) => onChange(e.target.value)}
        />
      )}
    </label>
  );
}

type RowResult = { status: string; values: Record<string, string> };

/** Batch runs one request per CSV row, two at a time, and offers the results as CSV. */
function Batch({ columns, required, run }: { columns: string[]; required: string[]; run: (row: Record<string, string>, signal: AbortSignal) => Promise<RowResult> }) {
  const lt = useLaunchText();
  const { t } = useI18n();
  const [rows, setRows] = useState<Record<string, string>[]>([]);
  const [results, setResults] = useState<(RowResult | null)[]>([]);
  const [ctrl, setCtrl] = useState<AbortController | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [fileName, setFileName] = useState("");
  const done = results.filter(Boolean).length;

  async function pick(file: File | undefined) {
    if (!file) return;
    setError(null);
    setResults([]);
    const recs = toRecords(parseCSV(await file.text()));
    const have = new Set(Object.keys(recs[0] ?? {}));
    if (recs.length === 0 || !required.every((c) => have.has(c.toLowerCase())) || !columns.some((c) => have.has(c.toLowerCase()))) {
      setRows([]);
      return setError(lt.badCsv);
    }
    if (recs.length > 200) {
      setRows([]);
      return setError(lt.tooManyRows);
    }
    setFileName(file.name.replace(/\.csv$/i, ""));
    setRows(recs);
  }

  async function runAll() {
    const c = new AbortController();
    setCtrl(c);
    const out: (RowResult | null)[] = rows.map(() => null);
    setResults([...out]);
    let next = 0;
    const worker = async () => {
      while (!c.signal.aborted && next < rows.length) {
        const i = next++;
        for (;;) {
          try {
            out[i] = await run(rows[i], c.signal);
          } catch (e) {
            if (e instanceof ApiError && e.status === 429 && !c.signal.aborted) {
              // The page allows a few requests a minute per visitor: wait and go on.
              await new Promise((r) => setTimeout(r, 20000));
              continue;
            }
            out[i] = { status: c.signal.aborted ? "stopped" : "failed", values: { error: c.signal.aborted ? "" : errorText(t, e) } };
          }
          break;
        }
        setResults([...out]);
      }
    };
    await Promise.all([worker(), worker()]);
    setCtrl(null);
  }

  function download() {
    const extra = [...new Set(results.flatMap((r) => Object.keys(r?.values ?? {})))];
    const head = [...columns, ...extra, "status"];
    const body = rows.map((row, i) => [...columns.map((c) => row[c.toLowerCase()] ?? ""), ...extra.map((k) => results[i]?.values[k] ?? ""), results[i]?.status ?? ""]);
    saveText(`${fileName || "batch"}-results.csv`, toCSV(head, body));
  }

  return (
    <div className="public-batch">
      <p className="muted">{lt.batchHint(columns.join(", "))}</p>
      <div className="access-actions">
        <label className="btn btn-quiet file-pick">
          {lt.chooseCsv}
          <input type="file" accept=".csv,text/csv" onChange={(e) => pick(e.target.files?.[0])} />
        </label>
        {rows.length > 0 && <span className="muted">{lt.rows(rows.length)}</span>}
        {rows.length > 0 &&
          (ctrl ? (
            <button className="btn btn-quiet" onClick={() => ctrl.abort()}>
              {lt.stop}
            </button>
          ) : (
            <button className="btn btn-primary" onClick={runAll}>
              {lt.runAll}
            </button>
          ))}
        {done > 0 && !ctrl && (
          <button className="btn btn-quiet" onClick={download}>
            {lt.downloadResults}
          </button>
        )}
      </div>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {results.length > 0 && (
        <div className="batch-progress" role="progressbar" aria-valuemin={0} aria-valuemax={rows.length} aria-valuenow={done} aria-label={lt.progress(done, rows.length)}>
          <m.span className="batch-bar" animate={{ width: `${(done / rows.length) * 100}%` }} transition={{ type: "spring", stiffness: 120, damping: 24 }} />
          <span className="batch-label">{lt.progress(done, rows.length)}</span>
        </div>
      )}
      {rows.length > 0 && (
        <div className="batch-table-wrap">
          <table className="batch-table">
            <thead>
              <tr>
                <th>#</th>
                {columns.map((c) => (
                  <th key={c}>{c}</th>
                ))}
                <th />
              </tr>
            </thead>
            <tbody>
              {rows.slice(0, 50).map((r, i) => (
                <tr key={i}>
                  <td className="muted">{i + 1}</td>
                  {columns.map((c) => (
                    <td key={c}>{r[c.toLowerCase()]}</td>
                  ))}
                  <td data-status={results[i]?.status ?? (ctrl ? "running" : "queued")}>{results[i] ? lt.status[results[i]!.status] ?? results[i]!.status : ctrl ? "…" : ""}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}
