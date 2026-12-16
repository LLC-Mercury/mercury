import { m } from "motion/react";
import {
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent,
} from "react";
import { type ChatBackend, type ChatMessage, type Conversation, type Step } from "../api";
import { codeText, errorText } from "../errors";
import { useI18n } from "../i18n";
import { Sources } from "../components/Sources";
import { Steps } from "../components/Steps";
import { checkVars, initialValues, plainSpecs, VarForm, varError, type VarSpec } from "../components/VarForm";
import { useVarText } from "../components/varStrings";
import { useLaunchText } from "../launch/strings";
import { MicIcon, recordingSupported, useReadAloud, useRecorder } from "../launch/voice";

type Props = {
  backend: ChatBackend;
  /** Changes when the chat should start over (another assistant). */
  scope: string;
  title: string;
  greeting: string;
  variables: string[];
  /** The variables with their declarations (required, type, default, options); wins over `variables`. */
  specs?: VarSpec[];
  ready: boolean;
  /** Console only: shows tokens and timing under answers. */
  details?: boolean;
  beforeSend?: () => Promise<void>;
  /** Public pages: what a visitor can do around the answers. */
  extras?: Extras;
};

export type Extras = {
  starters?: string[];
  rate?: (messageId: string, rating: number) => Promise<void>;
  followUps?: (messageId: string) => Promise<string[]>;
  readAloud?: boolean;
  /** The page's speech model; without it the browser's voice reads aloud. */
  speak?: (text: string) => Promise<Blob>;
  /** The page's speech-to-text model: adds a microphone button. */
  transcribe?: (audio: Blob, lang: string) => Promise<string>;
};

/** A chat window: streams answers, keeps conversations, can stop mid-answer. */
export function Chat({
  backend,
  scope,
  title,
  greeting,
  variables,
  specs,
  ready,
  details,
  beforeSend,
  extras,
}: Props) {
  const { t, lang } = useI18n();
  const lt = useLaunchText();
  const [next, setNext] = useState<{ id: string; list: string[] } | null>(null);
  const reader = useReadAloud(extras?.speak, lang);
  const [conversations, setConversations] = useState<Conversation[]>([]);
  const [convId, setConvId] = useState<string | null>(null);
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [inputs, setInputs] = useState<Record<string, string>>({});
  const [varErrors, setVarErrors] = useState<Record<string, string>>({});
  const vx = useVarText();
  const varSpecs = specs ?? plainSpecs(variables);
  // What the form shows and sends: defaults until the person types.
  const formValues = { ...initialValues(varSpecs), ...inputs };
  const [text, setText] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [ctrl, setCtrl] = useState<AbortController | null>(null);
  const log = useRef<HTMLDivElement>(null);
  const stick = useRef(true);
  const when = new Intl.DateTimeFormat(lang, {
    day: "numeric",
    month: "short",
    hour: "2-digit",
    minute: "2-digit",
  });

  const loadConversations = () =>
    backend.conversations().then(setConversations, () => undefined);
  useEffect(() => {
    loadConversations();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [scope]);

  useEffect(() => () => ctrl?.abort(), [ctrl]);

  // Keep the newest text in view unless the person scrolled up to read.
  useEffect(() => {
    const el = log.current;
    if (el && stick.current) el.scrollTop = el.scrollHeight;
  }, [messages]);

  const patchLast = (fn: (msg: ChatMessage) => ChatMessage) =>
    setMessages((list) =>
      list.map((x, i) => (i === list.length - 1 ? fn(x) : x)),
    );

  async function openConversation(id: string) {
    ctrl?.abort();
    setError(null);
    if (!id) {
      setConvId(null);
      setMessages([]);
      return;
    }
    try {
      setMessages(await backend.messages(id));
      setConvId(id);
      stick.current = true;
    } catch (e) {
      setError(errorText(t, e));
    }
  }

  async function send(e?: FormEvent, asked?: string) {
    e?.preventDefault();
    const query = (asked ?? text).trim();
    if (!query || ctrl || !ready) return;
    setError(null);
    if (!convId && varSpecs.length > 0) {
      const problems = checkVars(varSpecs, formValues, vx);
      setVarErrors(problems);
      if (Object.keys(problems).length > 0) return;
    }
    await beforeSend?.();
    const c = new AbortController();
    setCtrl(c);
    setNext(null);
    if (asked === undefined) setText("");
    let answered = "";
    stick.current = true;
    const isNew = !convId;
    setMessages((list) => [
      ...list,
      {
        id: `local-${Date.now()}`,
        query,
        answer: "",
        status: "streaming",
        model: "",
        tokens_in: 0,
        tokens_out: 0,
        latency_ms: 0,
        created_at: new Date().toISOString(),
      },
    ]);
    try {
      await backend.send(
        {
          conversation_id: convId ?? undefined,
          query,
          inputs: isNew ? formValues : undefined,
        },
        {
          start: (conv, msgId) => {
            setConvId(conv);
            patchLast((x) => ({ ...x, id: msgId }));
          },
          delta: (d) => patchLast((x) => ({ ...x, answer: x.answer + d })),
          step: (s) => patchLast((x) => addStep(x, s)),
          end: (r) => {
            // A ready answer cost nothing: suggesting more would call the model.
            if (r.status === "done" && !r.annotated) answered = r.message_id;
            patchLast((x) => ({
              ...x,
              status: r.status,
              tokens_in: r.usage.input_tokens,
              tokens_out: r.usage.output_tokens,
              latency_ms: r.latency_ms,
              cost: r.cost,
              model: r.model ?? x.model,
              fallback: r.fallback,
              citations: r.citations,
              steps: r.steps ?? x.steps,
              annotated: r.annotated,
            }));
          },
          error: (code, message) =>
            patchLast((x) => ({
              ...x,
              status: "error",
              error: codeText(t, code, message),
            })),
        },
        c.signal,
      );
    } catch (err) {
      if (c.signal.aborted) {
        patchLast((x) => ({ ...x, status: "stopped" }));
      } else {
        // Nothing was recorded: give the text back so it is not lost.
        setMessages((list) => list.slice(0, -1));
        setText(query);
        const bad = varError(err, vx);
        if (bad) setVarErrors({ [bad.field]: bad.text });
        else setError(errorText(t, err));
      }
    } finally {
      setCtrl(null);
      if (isNew) loadConversations();
    }
    if (answered && extras?.followUps) {
      extras.followUps(answered).then(
        (list) => list.length > 0 && setNext({ id: answered, list }),
        () => undefined,
      );
    }
  }

  async function rate(msg: ChatMessage, rating: number) {
    if (!extras?.rate) return;
    const value = msg.rating === rating ? 0 : rating;
    setMessages((list) => list.map((x) => (x.id === msg.id ? { ...x, rating: value } : x)));
    try {
      await extras.rate(msg.id, value);
    } catch (err) {
      setMessages((list) => list.map((x) => (x.id === msg.id ? { ...x, rating: msg.rating } : x)));
      setError(errorText(t, err));
    }
  }

  function speak(msg: ChatMessage) {
    reader.toggle(msg.id, msg.answer).catch((err) => setError(errorText(t, err)));
  }

  const transcribe = extras?.transcribe;
  const mic = useRecorder(
    (audio) => transcribe!(audio, lang),
    (said) => said && setText((cur) => (cur.trim() ? `${cur.trimEnd()} ${said}` : said)),
    (err) => setError(err instanceof DOMException ? lt.micDenied : errorText(t, err)),
  );

  function onKey(e: KeyboardEvent<HTMLTextAreaElement>) {
    if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault();
      send();
    }
  }

  const showForm = !convId && varSpecs.length > 0;

  return (
    <div className="chat">
      <div className="chat-head">
        <h2>{title}</h2>
        {conversations.length > 0 && (
          <select
            aria-label={t.history}
            value={convId ?? ""}
            onChange={(e) => openConversation(e.target.value)}
          >
            <option value="">{t.newChat}</option>
            {conversations.map((c) => (
              <option key={c.id} value={c.id}>
                {c.title || "…"}, {when.format(new Date(c.updated_at))}
              </option>
            ))}
          </select>
        )}
        {convId && (
          <button
            className="btn btn-quiet"
            onClick={() => openConversation("")}
          >
            {t.newChat}
          </button>
        )}
      </div>

      <div
        className="chat-log"
        ref={log}
        onScroll={(e) => {
          const el = e.currentTarget;
          stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 40;
        }}
        aria-live="polite"
      >
        {!ready ? (
          <p className="chat-empty">{t.configureFirst}</p>
        ) : (
          <>
            {greeting && !convId && (
              <p className="chat-answer chat-greeting">{greeting}</p>
            )}
            {messages.length === 0 && !greeting && !extras?.starters?.length && (
              <p className="chat-empty">{extras ? lt.emptyPublic : t.chatEmpty}</p>
            )}
            {messages.length === 0 && !convId && extras?.starters && extras.starters.length > 0 && (
              <div className="chat-starters">
                {extras.starters.map((q, i) => (
                  <m.button
                    key={q}
                    className="chat-chip"
                    initial={{ opacity: 0, y: 6 }}
                    animate={{ opacity: 1, y: 0 }}
                    transition={{ delay: 0.08 * i, duration: 0.25 }}
                    onClick={() => send(undefined, q)}
                  >
                    {q}
                  </m.button>
                ))}
              </div>
            )}
          </>
        )}
        {messages.map((msg) => (
          <div key={msg.id} className="chat-turn">
            <p className="chat-query">{msg.query}</p>
            <Steps steps={msg.steps} live={msg.status === "streaming"} />
            <div className={`chat-answer status-${msg.status}`}>
              {msg.answer}
              {msg.status === "streaming" && (
                <m.span
                  className="chat-bead"
                  aria-label={msg.answer ? undefined : t.thinking}
                  animate={{ scale: [1, 1.25, 1], opacity: [0.7, 1, 0.7] }}
                  transition={{
                    duration: 1.1,
                    repeat: Infinity,
                    ease: "easeInOut",
                  }}
                />
              )}
            </div>
            {msg.status !== "streaming" && <Sources citations={msg.citations} />}
            {extras && msg.status === "done" && !msg.id.startsWith("local-") && (
              <div className="chat-tools">
                {msg.annotated && <span className="chat-ready">{lt.readyMark}</span>}
                {extras.rate && (
                  <>
                    <button className="chat-tool" aria-pressed={msg.rating === 1} aria-label={lt.like} title={lt.like} onClick={() => rate(msg, 1)}>
                      <Thumb up />
                    </button>
                    <button className="chat-tool" aria-pressed={msg.rating === -1} aria-label={lt.dislike} title={lt.dislike} onClick={() => rate(msg, -1)}>
                      <Thumb />
                    </button>
                  </>
                )}
                {extras.readAloud && reader.available && (
                  <button
                    className="chat-tool"
                    aria-pressed={reader.playing === msg.id}
                    aria-busy={reader.loading === msg.id}
                    aria-label={reader.playing === msg.id ? lt.stopReading : lt.readAloudButton}
                    title={reader.playing === msg.id ? lt.stopReading : lt.readAloudButton}
                    onClick={() => speak(msg)}
                  >
                    <Speaker on={reader.playing === msg.id} />
                  </button>
                )}
              </div>
            )}
            {next && next.id === msg.id && !ctrl && (
              <div className="chat-next" aria-label={lt.next}>
                {next.list.map((q, i) => (
                  <m.button
                    key={q}
                    className="chat-chip"
                    initial={{ opacity: 0, y: 6 }}
                    animate={{ opacity: 1, y: 0 }}
                    transition={{ delay: 0.06 * i, duration: 0.22 }}
                    onClick={() => send(undefined, q)}
                  >
                    {q}
                  </m.button>
                ))}
              </div>
            )}
            {msg.status === "error" && (
              <p className="form-error">{msg.error}</p>
            )}
            {msg.status === "stopped" && !details && (
              <p className="chat-meta">{t.stopped}</p>
            )}
            {details && (msg.status === "done" || msg.status === "stopped") && (
              <p className="chat-meta">
                {msg.status === "stopped" && `${t.stopped}. `}
                {msg.tokens_in + msg.tokens_out > 0 &&
                  `${t.tokens(msg.tokens_in, msg.tokens_out)}, `}
                {msg.cost != null && `${t.money(msg.cost)}, `}
                {msg.latency_ms > 0 && t.seconds(msg.latency_ms)}
                {msg.fallback && `, ${t.answeredByFallback(msg.model)}`}
              </p>
            )}
          </div>
        ))}
      </div>

      {error && (
        <p className="form-error chat-error" role="alert">
          {error}
        </p>
      )}

      {showForm && ready && (
        <VarForm
          specs={varSpecs}
          values={formValues}
          errors={varErrors}
          onChange={(v) => {
            setInputs(v);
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
          disabled={!ready}
          onChange={(e) => setText(e.target.value)}
          onKeyDown={onKey}
        />
        <div className="chat-compose-actions">
          {transcribe && recordingSupported() && (
            <button
              type="button"
              className="chat-mic"
              aria-pressed={mic.state === "recording"}
              aria-busy={mic.state === "working"}
              aria-label={mic.state === "recording" ? lt.micStop : mic.state === "working" ? lt.micWorking : lt.micStart}
              title={mic.state === "recording" ? lt.micStop : mic.state === "working" ? lt.micWorking : lt.micStart}
              disabled={!ready || !!ctrl || mic.state === "working"}
              onClick={() => (mic.state === "recording" ? mic.stop() : mic.start())}
            >
              <MicIcon recording={mic.state === "recording"} />
            </button>
          )}
          {ctrl ? (
            <button
              type="button"
              className="btn btn-quiet"
              onClick={() => ctrl.abort()}
            >
              {t.stop}
            </button>
          ) : (
            <button
              type="submit"
              className="btn btn-primary"
              disabled={!ready || !text.trim()}
            >
              {t.send}
            </button>
          )}
        </div>
      </form>
    </div>
  );
}

/**
 * Folds an agent step into the message. A thought step means the text
 * streamed so far was the agent thinking aloud, not the answer; a tool step
 * arrives once as running and again, with the same id, when it finishes.
 */
function addStep(msg: ChatMessage, s: Step): ChatMessage {
  const steps = msg.steps ?? [];
  if (s.kind === "thought") return { ...msg, answer: "", steps: [...steps, s] };
  const i = steps.findIndex((x) => x.id === s.id);
  if (i < 0) return { ...msg, answer: msg.answer.trim() ? msg.answer : "", steps: [...steps, s] };
  return { ...msg, steps: steps.map((x, k) => (k === i ? s : x)) };
}

function Thumb({ up }: { up?: boolean }) {
  return (
    <svg width="16" height="16" viewBox="0 0 16 16" aria-hidden="true" style={up ? undefined : { transform: "rotate(180deg)" }}>
      <path d="M2 7h2.5v7H2zM6 14h5.6a1.5 1.5 0 0 0 1.47-1.2l.9-4.5A1.5 1.5 0 0 0 12.5 6.5H9.5l.5-2.6A1.4 1.4 0 0 0 7.5 3L6 7z" fill="none" stroke="currentColor" strokeWidth="1.3" strokeLinejoin="round" />
    </svg>
  );
}

function Speaker({ on }: { on: boolean }) {
  return (
    <svg width="16" height="16" viewBox="0 0 16 16" aria-hidden="true">
      <path d="M2 6h2.5L8 3v10L4.5 10H2z" fill="none" stroke="currentColor" strokeWidth="1.3" strokeLinejoin="round" />
      {on ? (
        <path d="M11 5.5l3 5M14 5.5l-3 5" stroke="currentColor" strokeWidth="1.3" strokeLinecap="round" />
      ) : (
        <path d="M10.5 5.5a3.5 3.5 0 0 1 0 5M12.5 3.8a6 6 0 0 1 0 8.4" fill="none" stroke="currentColor" strokeWidth="1.3" strokeLinecap="round" />
      )}
    </svg>
  );
}
