import { useRef, useState } from "react";
import { ApiError } from "../api";
import { VarForm, type VarSpec } from "../components/VarForm";
import { codeText, errorText } from "../errors";
import { useI18n } from "../i18n";
import { checkValues, defaultsOf, inputsOf, type FieldProblem } from "./textGenForm";
import { useTextGenText, type TextGenText } from "./textGenStrings";
import type { CompletionRun } from "./textGenApi";

type Result = { key: number; id: string; text: string; status: "streaming" | "done" | "stopped" | "error"; error?: string; rating?: number };

const MAX_RESULTS = 10;

/** problemText is the sentence for a field's problem. */
export function problemText(x: TextGenText, p: FieldProblem): string {
  return p === "required" ? x.required : p === "number" ? x.number : p === "option" ? x.option : x.tooLong;
}

/**
 * CompletionRunner is the form of a text generator and its results: fill in
 * the fields, generate (the text streams in), copy it, rate it, regenerate it
 * or ask for "more like this". Every run stands alone: nothing is remembered
 * between them. The console preview and the public page differ only in how
 * `run` reaches the server and whether `rate` is there.
 */
export function CompletionRunner(props: {
  specs: VarSpec[];
  run: CompletionRun;
  /** Records a like (1), a dislike (-1) or takes it back (0); absent hides the buttons. */
  rate?: (messageId: string, rating: number) => Promise<void>;
  /** False disables running (no model chosen yet); `notReady` says why. */
  ready?: boolean;
  notReady?: string;
  /** Called before each run, e.g. to save a draft first. */
  beforeRun?: () => Promise<void>;
  /** Lays the form beside the results (the public page) instead of above them. */
  split?: boolean;
}) {
  const { specs, run, rate, ready = true, notReady, beforeRun, split } = props;
  const x = useTextGenText();
  const { t } = useI18n();
  const [typed, setTyped] = useState<Record<string, string>>({});
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [results, setResults] = useState<Result[]>([]);
  const [ctrl, setCtrl] = useState<AbortController | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [copied, setCopied] = useState("");
  const seq = useRef(0);
  const values = { ...defaultsOf(specs), ...typed };

  async function generate(variationOf?: string) {
    if (ctrl) return;
    const problems = checkValues(specs, values);
    setErrors(Object.fromEntries(Object.entries(problems).map(([k, p]) => [k, problemText(x, p)])));
    if (Object.keys(problems).length > 0) return;
    setError(null);
    const c = new AbortController();
    setCtrl(c);
    const key = ++seq.current;
    const patch = (p: Partial<Result>) => setResults((list) => list.map((r) => (r.key === key ? { ...r, ...p } : r)));
    try {
      await beforeRun?.();
      const first: Result = { key, id: "", text: "", status: "streaming" };
      // "More like this" adds a card above the others; a fresh run starts the list over.
      setResults((list) => (variationOf ? [first, ...list].slice(0, MAX_RESULTS) : [first]));
      let text = "";
      await run(
        { inputs: inputsOf(specs, values), variation_of: variationOf },
        {
          start: (id) => patch({ id }),
          delta: (d) => patch({ text: (text += d) }),
          end: (e) => patch({ status: e.status === "error" ? "error" : e.status, id: e.message_id }),
          error: (code, message) => patch({ status: "error", error: codeText(t, code, message) }),
        },
        c.signal,
      );
    } catch (err) {
      if (c.signal.aborted) patch({ status: "stopped" });
      else {
        setResults((list) => list.filter((r) => r.key !== key));
        if (err instanceof ApiError && err.field && (err.code === "missing_variable" || err.code === "invalid_variable")) {
          setErrors({ [err.field]: err.code === "missing_variable" ? x.required : err.message.includes("number") ? x.number : x.option });
        } else setError(errorText(t, err));
      }
    } finally {
      setCtrl(null);
    }
  }

  async function like(r: Result, value: number) {
    if (!rate) return;
    const next = r.rating === value ? 0 : value;
    setResults((list) => list.map((q) => (q.key === r.key ? { ...q, rating: next } : q)));
    try {
      await rate(r.id, next);
    } catch (e) {
      setResults((list) => list.map((q) => (q.key === r.key ? { ...q, rating: r.rating } : q)));
      setError(errorText(t, e));
    }
  }

  const form = (
    <form
      className="public-fields textgen-form"
      onSubmit={(e) => {
        e.preventDefault();
        void generate();
      }}
    >
      {specs.length > 0 ? (
        <VarForm
          specs={specs}
          values={values}
          errors={errors}
          onChange={(v) => {
            setTyped(v);
            setErrors({});
          }}
        />
      ) : null}
      <div className="access-actions">
        {ctrl ? (
          <button type="button" className="btn btn-quiet" onClick={() => ctrl.abort()}>
            {x.stop}
          </button>
        ) : (
          <button className="btn btn-primary" disabled={!ready}>
            {results.length > 0 ? x.regenerate : x.generate}
          </button>
        )}
        {!ready && notReady && <span className="field-hint">{notReady}</span>}
      </div>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
    </form>
  );

  const out = (
    <section className="public-result textgen-results" aria-live="polite" aria-label={x.result}>
      {results.length === 0 && <p className="public-placeholder">{x.resultEmpty}</p>}
      {results.map((r) => (
        <article key={r.key} className="textgen-card">
          <div className={`chat-answer status-${r.status}`}>
            {r.text}
            {r.status === "streaming" && <span className="chat-bead" aria-label={r.text ? undefined : x.thinking} />}
          </div>
          {r.status === "error" && <p className="form-error">{r.error ?? x.tryAgain}</p>}
          {r.status === "stopped" && <p className="chat-meta">{x.stopped}</p>}
          {r.status === "done" && r.id && (
            <div className="chat-tools">
              <button
                className="chat-tool chat-tool-text"
                onClick={async () => {
                  await navigator.clipboard?.writeText(r.text).catch(() => undefined);
                  setCopied(r.id);
                  window.setTimeout(() => setCopied(""), 1500);
                }}
              >
                {copied === r.id ? x.copied : x.copy}
              </button>
              {rate && (
                <>
                  <button className="chat-tool" aria-pressed={r.rating === 1} aria-label={x.like} title={x.like} onClick={() => like(r, 1)}>
                    👍
                  </button>
                  <button className="chat-tool" aria-pressed={r.rating === -1} aria-label={x.dislike} title={x.dislike} onClick={() => like(r, -1)}>
                    👎
                  </button>
                </>
              )}
              <button className="chat-tool chat-tool-text" disabled={!!ctrl || !ready} onClick={() => void generate(r.id)}>
                {x.moreLikeThis}
              </button>
            </div>
          )}
        </article>
      ))}
    </section>
  );

  return split ? (
    <div className="public-split">
      {form}
      {out}
    </div>
  ) : (
    <div className="textgen-runner">
      {form}
      {out}
    </div>
  );
}
