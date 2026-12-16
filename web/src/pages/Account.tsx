import { useEffect, useState, type FormEvent } from "react";
import { api, type Account as AccountInfo, type SessionInfo } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { loadMeta } from "../signin";
import { deviceName, useAccountText } from "./accountStrings";
import "./account.css";

/** The signed-in person's own page: password and the devices they are signed in on. */
export function Account({ account, onClose }: { account: AccountInfo; onClose: () => void }) {
  const at = useAccountText();
  return (
    <main className="account">
      <div className="account-head">
        <button className="btn btn-quiet" onClick={onClose}>
          {at.back}
        </button>
        <div>
          <h1>{at.account}</h1>
          <p className="muted">
            {account.name}, {account.email}
          </p>
        </div>
      </div>
      <PasswordForm />
      <Sessions />
    </main>
  );
}

function PasswordForm() {
  const { t } = useI18n();
  const at = useAccountText();
  const [hasPassword, setHasPassword] = useState<boolean | null>(null);
  const [passwordLogin, setPasswordLogin] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState<string | null>(null);

  useEffect(() => {
    api
      .hasPassword()
      .then(setHasPassword)
      .catch(() => setHasPassword(true));
    loadMeta().then((m) => setPasswordLogin(m?.password_login !== false));
  }, []);

  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const form = e.currentTarget;
    const f = new FormData(form);
    const next = String(f.get("next") ?? "");
    if (next !== String(f.get("repeat") ?? "")) {
      setError(at.mismatch);
      setDone(null);
      return;
    }
    setBusy(true);
    setError(null);
    setDone(null);
    try {
      await api.changePassword(String(f.get("current") ?? ""), next);
      form.reset();
      setDone(hasPassword ? at.changed : at.setDone);
      setHasPassword(true);
    } catch (err) {
      setError(errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  if (hasPassword === null) return null;
  const blocked = !hasPassword && !passwordLogin;
  return (
    <section className="account-section" aria-labelledby="pw-title">
      <h2 id="pw-title">{at.passwordTitle}</h2>
      <p className="lead">{blocked ? at.passwordOff : hasPassword ? at.passwordLead : at.passwordFirstLead}</p>
      {!blocked && (
        <form className="account-form" onSubmit={submit} noValidate>
          {hasPassword && (
            <label className="field" htmlFor="pw-current">
              <span className="field-label">{at.current}</span>
              <input id="pw-current" name="current" type="password" autoComplete="current-password" required />
            </label>
          )}
          <label className="field" htmlFor="pw-next">
            <span className="field-label">{at.next}</span>
            <input id="pw-next" name="next" type="password" autoComplete="new-password" minLength={8} required />
            <span className="field-hint">{at.nextHint}</span>
          </label>
          <label className="field" htmlFor="pw-repeat">
            <span className="field-label">{at.repeat}</span>
            <input id="pw-repeat" name="repeat" type="password" autoComplete="new-password" required />
          </label>
          {error && (
            <p className="form-error" role="alert">
              {error}
            </p>
          )}
          {done && (
            <p className="account-ok" role="status">
              {done}
            </p>
          )}
          <div className="row-actions">
            <button className="btn btn-primary" type="submit" disabled={busy}>
              {hasPassword ? at.change : at.setFirst}
            </button>
          </div>
        </form>
      )}
    </section>
  );
}

function Sessions() {
  const { t, lang } = useI18n();
  const at = useAccountText();
  const [list, setList] = useState<SessionInfo[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [note, setNote] = useState<string | null>(null);
  const when = new Intl.DateTimeFormat(lang, { day: "numeric", month: "long", hour: "2-digit", minute: "2-digit" });

  const load = () =>
    api
      .sessions()
      .then(setList)
      .catch((e) => setError(errorText(t, e)));
  // eslint-disable-next-line react-hooks/exhaustive-deps
  useEffect(() => void load(), []);

  const run = async (fn: () => Promise<unknown>) => {
    setError(null);
    setNote(null);
    try {
      await fn();
      await load();
    } catch (e) {
      setError(errorText(t, e));
    }
  };
  const others = (list ?? []).filter((s) => !s.current);

  return (
    <section className="account-section" aria-labelledby="sessions-title">
      <h2 id="sessions-title">{at.sessionsTitle}</h2>
      <p className="lead">{at.sessionsLead}</p>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {note && (
        <p className="account-ok" role="status">
          {note}
        </p>
      )}
      {list === null ? (
        <p className="muted">{at.loading}</p>
      ) : (
        <ul className="session-list">
          {list.map((s) => (
            <li key={s.id} className="session-row">
              <span className="session-name">
                {deviceName(s.user_agent, at.unknownDevice)}
                {s.current && <span className="role-chip">{at.thisDevice}</span>}
              </span>
              <p className="session-meta">
                {s.ip ? `${s.ip}. ` : ""}
                {at.started}: {when.format(new Date(s.created_at))}. {at.lastUsed}: {when.format(new Date(s.last_used_at))}
              </p>
              {!s.current && (
                <button className="btn btn-quiet btn-small" onClick={() => run(() => api.revokeSession(s.id))}>
                  {at.endSession}
                </button>
              )}
            </li>
          ))}
        </ul>
      )}
      {list !== null && (
        <div className="row-actions">
          {others.length > 0 ? (
            <button
              className="btn btn-quiet"
              onClick={() =>
                run(async () => {
                  const n = await api.revokeOtherSessions();
                  setNote(at.endedOthers(n));
                })
              }
            >
              {at.endOthers}
            </button>
          ) : (
            <p className="muted">{at.noOthers}</p>
          )}
        </div>
      )}
    </section>
  );
}
