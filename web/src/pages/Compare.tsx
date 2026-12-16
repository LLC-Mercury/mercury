import { AnimatePresence, m } from "motion/react";
import {
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent,
} from "react";
import { api, type Citation, type CompareBody, type Provider } from "../api";
import { codeText, errorText } from "../errors";
import { useI18n } from "../i18n";
import { Sources } from "../components/Sources";
import { checkVars, initialValues, plainSpecs, VarForm, type VarSpec } from "../components/VarForm";
import { useVarText } from "../components/varStrings";
import { ModelPicker } from "./ModelPicker";

type Turn = {
  query: string;
  answer: string;
  status: "streaming" | "done" | "stopped" | "error";
  error?: string;
  tokensIn: number;
  tokensOut: number;
  latency: number;
  cost: number | null;
  citations?: Citation[];
};

type Column = {
  id: number;
  credentialId: string;
  model: string;
  turns: Turn[];
};

const MAX_COLUMNS = 3;
let nextId = 1;

/**
 * Side-by-side comparison: one question goes to up to three models with the
 * assistant's current instructions. Histories live here, per column.
 */
export function Compare(props: {
  orbitId: string;
  assistantId: string;
  providers: Provider[];
  current: { credentialId: string; model: string };
  variables: string[];
  /** The variables with their declarations; wins over `variables`. */
  specs?: VarSpec[];
  canEdit: boolean;
  beforeSend: () => Promise<void>;
  onUseModel: (credentialId: string, model: string) => void;
}) {
  const {
    orbitId,
    assistantId,
    providers,
    current,
    variables,
    specs,
    canEdit,
    beforeSend,
    onUseModel,
  } = props;
  const { t } = useI18n();
  const [columns, setColumns] = useState<Column[]>(() => [
    {
      id: nextId++,
      credentialId: current.credentialId,
      model: current.model,
      turns: [],
    },
    { id: nextId++, credentialId: "", model: "", turns: [] },
  ]);
  const [typed, setTyped] = useState<Record<string, string>>({});
  const [varErrors, setVarErrors] = useState<Record<string, string>>({});
  const vx = useVarText();
  const varSpecs = specs ?? plainSpecs(variables);
  const inputs = { ...initialValues(varSpecs), ...typed };
  const [text, setText] = useState("");
  const [error, setError] = useState<string | null>(null);
  const ctrls = useRef(new Map<number, AbortController>());
  const [busy, setBusy] = useState(false);

  useEffect(() => () => ctrls.current.forEach((c) => c.abort()), []);

  const patchTurn = (colId: number, fn: (x: Turn) => Turn) =>
    setColumns((cols) =>
      cols.map((c) =>
        c.id === colId
          ? {
              ...c,
              turns: c.turns.map((x, i) =>
                i === c.turns.length - 1 ? fn(x) : x,
              ),
            }
          : c,
      ),
    );

  const ready = columns.filter((c) => c.credentialId && c.model);
  const started = columns.some((c) => c.turns.length > 0);

  async function send(e?: FormEvent) {
    e?.preventDefault();
    const query = text.trim();
    if (!query || busy || ready.length === 0) return;
    setError(null);
    const problems = checkVars(varSpecs, inputs, vx);
    setVarErrors(problems);
    if (Object.keys(problems).length > 0) return;
    await beforeSend();
    setText("");
    setBusy(true);
    const blank: Turn = {
      query,
      answer: "",
      status: "streaming",
      tokensIn: 0,
      tokensOut: 0,
      latency: 0,
      cost: null,
    };
    setColumns((cols) =>
      cols.map((c) =>
        c.credentialId && c.model ? { ...c, turns: [...c.turns, blank] } : c,
      ),
    );

    await Promise.all(
      ready.map(async (col) => {
        const history: CompareBody["history"] = col.turns
          .filter((x) => x.answer && x.status !== "error")
          .flatMap((x) => [
            { role: "user" as const, content: x.query },
            { role: "assistant" as const, content: x.answer },
          ]);
        const ctrl = new AbortController();
        ctrls.current.set(col.id, ctrl);
        try {
          await api.compare(
            orbitId,
            assistantId,
            {
              credential_id: col.credentialId,
              model: col.model,
              query,
              inputs,
              history,
            },
            {
              start: () => undefined,
              delta: (d) =>
                patchTurn(col.id, (x) => ({ ...x, answer: x.answer + d })),
              end: (r) =>
                patchTurn(col.id, (x) => ({
                  ...x,
                  status: r.status,
                  tokensIn: r.usage.input_tokens,
                  tokensOut: r.usage.output_tokens,
                  latency: r.latency_ms,
                  cost: r.cost,
                  citations: r.citations,
                })),
              error: (code, message) =>
                patchTurn(col.id, (x) => ({
                  ...x,
                  status: "error",
                  error: codeText(t, code, message),
                })),
            },
            ctrl.signal,
          );
        } catch (err) {
          patchTurn(col.id, (x) =>
            ctrl.signal.aborted
              ? { ...x, status: "stopped" }
              : { ...x, status: "error", error: errorText(t, err) },
          );
        } finally {
          ctrls.current.delete(col.id);
        }
      }),
    );
    setBusy(false);
  }

  function onKey(e: KeyboardEvent<HTMLTextAreaElement>) {
    if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault();
      send();
    }
  }

  return (
    <div className="compare">
      <div className="compare-head">
        <p className="muted">{t.compareHint}</p>
        <div className="compare-actions">
          {started && (
            <button
              className="btn btn-quiet"
              disabled={busy}
              onClick={() =>
                setColumns((cols) => cols.map((c) => ({ ...c, turns: [] })))
              }
            >
              {t.startOver}
            </button>
          )}
          {columns.length < MAX_COLUMNS && (
            <button
              className="btn btn-quiet"
              disabled={busy}
              onClick={() =>
                setColumns((cols) => [
                  ...cols,
                  { id: nextId++, credentialId: "", model: "", turns: [] },
                ])
              }
            >
              {t.addModel}
            </button>
          )}
        </div>
      </div>

      <div
        className="compare-grid"
        style={{
          gridTemplateColumns: `repeat(${columns.length}, minmax(0, 1fr))`,
        }}
      >
        <AnimatePresence initial={false}>
          {columns.map((col) => {
            const isCurrent =
              col.credentialId === current.credentialId &&
              col.model === current.model;
            return (
              <m.section
                key={col.id}
                className="compare-col"
                layout
                initial={{ opacity: 0, y: 8 }}
                animate={{ opacity: 1, y: 0 }}
                exit={{ opacity: 0 }}
                aria-label={col.model || t.chooseModel}
              >
                <div className="compare-col-head">
                  <fieldset
                    disabled={busy || col.turns.length > 0}
                    className="compare-picker"
                  >
                    <ModelPicker
                      orbitId={orbitId}
                      providers={providers}
                      credentialId={col.credentialId}
                      model={col.model}
                      onChange={(credentialId, model) =>
                        setColumns((cols) =>
                          cols.map((c) =>
                            c.id === col.id ? { ...c, credentialId, model } : c,
                          ),
                        )
                      }
                    />
                  </fieldset>
                  <div className="compare-col-tools">
                    {isCurrent ? (
                      <span className="muted">{t.currentModel}</span>
                    ) : (
                      canEdit &&
                      col.credentialId &&
                      col.model && (
                        <button
                          className="btn-text"
                          onClick={() =>
                            onUseModel(col.credentialId, col.model)
                          }
                        >
                          {t.useModel}
                        </button>
                      )
                    )}
                    {columns.length > 1 && (
                      <button
                        className="btn-text"
                        disabled={busy}
                        onClick={() =>
                          setColumns((cols) =>
                            cols.filter((c) => c.id !== col.id),
                          )
                        }
                      >
                        {t.removeModel}
                      </button>
                    )}
                  </div>
                </div>
                <div className="compare-log" aria-live="polite">
                  {col.turns.length === 0 && (
                    <p className="chat-empty">{t.pickModels}</p>
                  )}
                  {col.turns.map((x, i) => (
                    <div key={i} className="chat-turn">
                      <p className="chat-query">{x.query}</p>
                      <div className={`chat-answer status-${x.status}`}>
                        {x.answer}
                        {x.status === "streaming" && (
                          <m.span
                            className="chat-bead"
                            aria-label={x.answer ? undefined : t.thinking}
                            animate={{
                              scale: [1, 1.25, 1],
                              opacity: [0.7, 1, 0.7],
                            }}
                            transition={{
                              duration: 1.1,
                              repeat: Infinity,
                              ease: "easeInOut",
                            }}
                          />
                        )}
                      </div>
                      {x.status !== "streaming" && <Sources citations={x.citations} />}
                      {x.status === "error" && (
                        <p className="form-error">{x.error}</p>
                      )}
                      {(x.status === "done" || x.status === "stopped") && (
                        <p className="chat-meta">
                          {x.status === "stopped" && `${t.stopped}. `}
                          {x.tokensIn + x.tokensOut > 0 &&
                            `${t.tokens(x.tokensIn, x.tokensOut)}, `}
                          {x.cost != null && `${t.money(x.cost)}, `}
                          {x.latency > 0 && t.seconds(x.latency)}
                        </p>
                      )}
                    </div>
                  ))}
                </div>
              </m.section>
            );
          })}
        </AnimatePresence>
      </div>

      {error && (
        <p className="form-error chat-error" role="alert">
          {error}
        </p>
      )}
      {varSpecs.length > 0 && (
        <VarForm
          specs={varSpecs}
          values={inputs}
          errors={varErrors}
          onChange={(v) => {
            setTyped(v);
            setVarErrors({});
          }}
        />
      )}
      <form className="chat-compose" onSubmit={send}>
        <textarea
          aria-label={t.ask}
          placeholder={t.ask}
          value={text}
          rows={Math.min(6, Math.max(1, text.split("\n").length))}
          maxLength={20000}
          disabled={ready.length === 0}
          onChange={(e) => setText(e.target.value)}
          onKeyDown={onKey}
        />
        {busy ? (
          <button
            type="button"
            className="btn btn-quiet"
            onClick={() => ctrls.current.forEach((c) => c.abort())}
          >
            {t.stop}
          </button>
        ) : (
          <button
            type="submit"
            className="btn btn-primary"
            disabled={ready.length === 0 || !text.trim()}
          >
            {t.send}
          </button>
        )}
      </form>
    </div>
  );
}
