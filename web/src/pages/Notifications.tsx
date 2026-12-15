import { useEffect, useState, type FormEvent } from "react";
import { ApiError, notifyApi, type ChannelResult, type Channels, type Orbit, type TelegramChat } from "../api";
import { errorText } from "../errors";
import { useI18n, type Strings } from "../i18n";

const smtpVars = [
  "MERCURY_SMTP_HOST=smtp.example.com",
  "MERCURY_SMTP_PORT=587",
  "MERCURY_SMTP_USER=mercury@example.com",
  "MERCURY_SMTP_PASSWORD=…",
  "MERCURY_SMTP_FROM=Mercury <mercury@example.com>",
  "MERCURY_SMTP_TLS=starttls",
];

// Codes whose server message adds something useful (the mail server's reply).
const withDetail = new Set(["email_auth", "email_rejected", "email_unreachable", "telegram_error", "telegram_unreachable"]);

function channelText(t: Strings, code: string, detail?: string): string | null {
  const base = t.notify.errors[code];
  if (!base) return null;
  return withDetail.has(code) && detail ? `${base} ${detail}` : base;
}

function failText(t: Strings, err: unknown): string {
  if (err instanceof ApiError) return channelText(t, err.code, err.message) ?? errorText(t, err);
  return errorText(t, err);
}

/** Where flows send «a person is needed» messages: email and the orbit's Telegram bot. */
export function Notifications({ orbit }: { orbit: Orbit }) {
  const { t } = useI18n();
  const n = t.notify;
  const [ch, setCh] = useState<Channels | null>(null);
  const [error, setError] = useState<string | null>(null);
  const canEdit = orbit.role === "owner" || orbit.role === "admin";
  const [testChat, setTestChat] = useState("");

  const load = () =>
    notifyApi.channels(orbit.id).then(setCh, (e) => setError(errorText(t, e)));
  useEffect(() => {
    load();
  }, [orbit.id]); // eslint-disable-line react-hooks/exhaustive-deps

  return (
    <div className="notify">
      <p className="lead section-lead">{n.lead}</p>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {!canEdit && <p className="access-note">{n.adminsOnly}</p>}

      {ch && (
        <>
          <section className="notify-block" aria-labelledby="notify-email">
            <h3 id="notify-email">{n.emailTitle}</h3>
            {ch.email.configured ? (
              <p className="muted">{n.emailOn(ch.email.from ?? "")}</p>
            ) : (
              <>
                <p className="muted">{n.emailOff}</p>
                <pre className="notify-env">{smtpVars.join("\n")}</pre>
                <p className="muted notify-small">{n.emailDocs}</p>
              </>
            )}
            {canEdit && ch.email.configured && (
              <TestForm orbitId={orbit.id} channel="email" />
            )}
          </section>

          <section className="notify-block" aria-labelledby="notify-telegram">
            <h3 id="notify-telegram">{n.telegramTitle}</h3>
            {ch.telegram.configured ? (
              <BotCard
                orbitId={orbit.id}
                bot={ch.telegram.bot ?? ""}
                canEdit={canEdit}
                onChanged={load}
              />
            ) : canEdit ? (
              <ConnectBot orbitId={orbit.id} onConnected={load} />
            ) : null}
            {canEdit && ch.telegram.configured && (
              <>
                <FindChat orbitId={orbit.id} onPick={setTestChat} />
                <TestForm orbitId={orbit.id} channel="telegram" value={testChat} onValue={setTestChat} />
              </>
            )}
          </section>
        </>
      )}
    </div>
  );
}

function ConnectBot({ orbitId, onConnected }: { orbitId: string; onConnected: () => void }) {
  const { t } = useI18n();
  const n = t.notify;
  const [token, setToken] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await notifyApi.connectTelegram(orbitId, token.trim());
      setToken("");
      onConnected();
    } catch (err) {
      setError(failText(t, err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="notify-connect" onSubmit={submit}>
      <ol className="notify-steps">
        {n.howTo.map((s) => (
          <li key={s}>{s}</li>
        ))}
      </ol>
      <div className="key-form">
        <label className="field">
          <span className="field-label">{n.tokenLabel}</span>
          <input
            type="password"
            autoComplete="off"
            spellCheck={false}
            placeholder="123456789:AA…"
            value={token}
            onChange={(e) => setToken(e.target.value)}
            aria-invalid={error ? "true" : undefined}
          />
        </label>
        <button className="btn btn-primary" disabled={busy || token.trim() === ""}>
          {busy ? n.checking : n.connect}
        </button>
      </div>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
    </form>
  );
}

function BotCard(props: { orbitId: string; bot: string; canEdit: boolean; onChanged: () => void }) {
  const { orbitId, bot, canEdit, onChanged } = props;
  const { t } = useI18n();
  const n = t.notify;
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function disconnect() {
    setBusy(true);
    setError(null);
    try {
      await notifyApi.disconnectTelegram(orbitId);
      onChanged();
    } catch (err) {
      setError(errorText(t, err));
      setBusy(false);
    }
  }

  return (
    <div className="notify-bot">
      <p>
        <span className="notify-dot" aria-hidden="true" />
        {n.connected(bot)}
      </p>
      {canEdit &&
        (asking ? (
          <div className="notify-ask">
            <span className="muted">{n.disconnectAsk}</span>
            <button className="btn btn-quiet notify-danger" disabled={busy} onClick={disconnect}>
              {n.disconnectYes}
            </button>
            <button className="btn btn-text" onClick={() => setAsking(false)}>
              {t.cancel}
            </button>
          </div>
        ) : (
          <button className="btn btn-text" onClick={() => setAsking(true)}>
            {n.disconnect}
          </button>
        ))}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}

function FindChat({ orbitId, onPick }: { orbitId: string; onPick: (id: string) => void }) {
  const { t } = useI18n();
  const n = t.notify;
  const [chats, setChats] = useState<TelegramChat[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [copied, setCopied] = useState<string | null>(null);

  async function find() {
    setBusy(true);
    setError(null);
    try {
      setChats(await notifyApi.telegramChats(orbitId));
    } catch (err) {
      setError(failText(t, err));
    } finally {
      setBusy(false);
    }
  }

  async function copy(id: string) {
    await navigator.clipboard?.writeText(id).catch(() => undefined);
    setCopied(id);
    window.setTimeout(() => setCopied((c) => (c === id ? null : c)), 1600);
  }

  return (
    <div className="notify-sub">
      <h4>{n.chatsTitle}</h4>
      <p className="muted">{n.chatsHint}</p>
      <div>
        <button className="btn btn-quiet" disabled={busy} onClick={find}>
          {busy ? n.searching : n.findChats}
        </button>
      </div>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {chats && chats.length === 0 && <p className="access-note">{n.noChats}</p>}
      {chats && chats.length > 0 && (
        <ul className="notify-chats">
          {chats.map((c) => (
            <li key={c.id}>
              <span className="notify-chat-name">
                {c.title || (c.username ? `@${c.username}` : c.id)}
                <span className="muted"> · {n.chatTypes[c.type] ?? c.type}</span>
              </span>
              <code>{c.id}</code>
              <span className="notify-chat-actions">
                <button className="btn btn-text" onClick={() => copy(c.id)}>
                  {copied === c.id ? t.copied : t.copy}
                </button>
                <button className="btn btn-text" onClick={() => onPick(c.id)}>
                  {n.pick}
                </button>
              </span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

function TestForm(props: {
  orbitId: string;
  channel: "email" | "telegram";
  value?: string;
  onValue?: (v: string) => void;
}) {
  const { orbitId, channel } = props;
  const { t } = useI18n();
  const n = t.notify;
  const [own, setOwn] = useState("");
  const value = props.value ?? own;
  const setValue = props.onValue ?? setOwn;
  const [busy, setBusy] = useState(false);
  // Kept as data, not text, so switching the language re-renders it.
  const [result, setResult] = useState<ChannelResult | { ok: false; err: unknown } | null>(null);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setResult(null);
    try {
      const v = value.trim();
      const res = await notifyApi.test(orbitId, channel === "email" ? { email: v } : { telegram_chat: v });
      setResult(res[channel] ?? { ok: false, code: "unknown" });
    } catch (err) {
      setResult({ ok: false, err });
    } finally {
      setBusy(false);
    }
  }

  let text = "";
  if (result?.ok) text = channel === "email" ? n.sentEmail : n.sentTelegram;
  else if (result && "err" in result) text = failText(t, result.err);
  else if (result) text = channelText(t, result.code ?? "", result.message) ?? result.message ?? t.errors.unknown;

  const id = `notify-test-${channel}`;
  return (
    <form className="notify-sub" onSubmit={submit} aria-labelledby={`${id}-title`}>
      <h4 id={`${id}-title`}>{n.testTitle}</h4>
      <p className="muted">{n.testHint}</p>
      <div className="key-form">
        <label className="field" htmlFor={id}>
          <span className="field-label">{channel === "email" ? n.testEmail : n.testChat}</span>
          <input
            id={id}
            type={channel === "email" ? "email" : "text"}
            inputMode={channel === "email" ? "email" : "text"}
            spellCheck={false}
            placeholder={channel === "email" ? "name@example.com" : "123456789"}
            value={value}
            onChange={(e) => setValue(e.target.value)}
          />
        </label>
        <button className="btn btn-quiet" disabled={busy || value.trim() === ""}>
          {busy ? n.sending : n.send}
        </button>
      </div>
      {result && (
        <p className={result.ok ? "notify-ok" : "form-error"} role={result.ok ? "status" : "alert"}>
          {text}
        </p>
      )}
    </form>
  );
}
