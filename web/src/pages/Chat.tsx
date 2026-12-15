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

type Props = {
  backend: ChatBackend;
  /** Changes when the chat should start over (another assistant). */
  scope: string;
  title: string;
  greeting: string;
  variables: string[];
  ready: boolean;
  /** Console only: shows tokens and timing under answers. */
  details?: boolean;
  beforeSend?: () => Promise<void>;
};

/** A chat window: streams answers, keeps conversations, can stop mid-answer. */
export function Chat({
  backend,
  scope,
  title,
  greeting,
  variables,
  ready,
  details,
  beforeSend,
}: Props) {
  const { t, lang } = useI18n();
  const [conversations, setConversations] = useState<Conversation[]>([]);
  const [convId, setConvId] = useState<string | null>(null);
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [inputs, setInputs] = useState<Record<string, string>>({});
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

  async function send(e?: FormEvent) {
    e?.preventDefault();
    const query = text.trim();
    if (!query || ctrl || !ready) return;
    setError(null);
    await beforeSend?.();
    const c = new AbortController();
    setCtrl(c);
    setText("");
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
          inputs: isNew ? inputs : undefined,
        },
        {
          start: (conv, msgId) => {
            setConvId(conv);
            patchLast((x) => ({ ...x, id: msgId }));
          },
          delta: (d) => patchLast((x) => ({ ...x, answer: x.answer + d })),
          step: (s) => patchLast((x) => addStep(x, s)),
          end: (r) =>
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
            })),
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
        setError(errorText(t, err));
      }
    } finally {
      setCtrl(null);
      if (isNew) loadConversations();
    }
  }

  function onKey(e: KeyboardEvent<HTMLTextAreaElement>) {
    if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault();
      send();
    }
  }

  const showForm = !convId && variables.length > 0;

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
            {messages.length === 0 && !greeting && (
              <p className="chat-empty">{t.chatEmpty}</p>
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
        <div className="chat-inputs">
          {variables.map((v) => (
            <label key={v} className="field">
              <span className="field-label">{v}</span>
              <input
                value={inputs[v] ?? ""}
                maxLength={2000}
                onChange={(e) => setInputs({ ...inputs, [v]: e.target.value })}
              />
            </label>
          ))}
        </div>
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
