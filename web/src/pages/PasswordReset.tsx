import { m } from "motion/react";
import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { api, ApiError } from "../api";
import { MercuryMark } from "../components/MercuryMark";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { loadMeta } from "../signin";
import { keepResetToken, keptResetToken, passwordProblem, resetFailure, resetToken, type ResetPage } from "./resetModel";
import { useResetText } from "./resetStrings";
import "./reset.css";

function Frame(props: { title: string; children: ReactNode }) {
  const { t } = useI18n();
  return (
    <main className="auth">
      <section className="auth-mark" aria-hidden="false">
        <MercuryMark size={104} />
        <h1 className="wordmark">Mercury</h1>
        <p className="tagline">{t.tagline}</p>
      </section>
      <section className="auth-panel">
        <div className="auth-form reset-form">
          <h2>{props.title}</h2>
          {props.children}
        </div>
      </section>
    </main>
  );
}

/** Leaves the reset pages for the sign-in screen with a fresh page, so no stale session stays in memory. */
const toSignIn = () => location.assign("/");

export function ResetPages({ page }: { page: ResetPage }) {
  return page === "forgot" ? <Forgot /> : <Reset />;
}

/** /forgot: the email form, then a note that is the same whatever the answer. */
function Forgot() {
  const r = useResetText();
  const [email, setEmail] = useState("");
  const [state, setState] = useState<"form" | "sent">("form");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [off, setOff] = useState(false);

  // A server without email has nothing to offer here.
  useEffect(() => {
    loadMeta().then((meta) => setOff(meta?.password_reset === false));
  }, []);

  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    if (!email.trim()) {
      setError(r.problems.email);
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await api.forgotPassword(email.trim());
      setState("sent");
    } catch (err) {
      const kind = err instanceof ApiError && err.code === "email_not_configured" ? "unavailable" : err instanceof ApiError ? resetFailure(err.code) : "other";
      setError(r.failures[kind] ?? r.failures.other);
    } finally {
      setBusy(false);
    }
  }

  if (state === "sent") {
    return (
      <Frame title={r.sentTitle}>
        <m.div initial={{ opacity: 0, y: 6 }} animate={{ opacity: 1, y: 0 }} className="reset-note" role="status">
          <p>{r.sentBody}</p>
          <p className="field-hint">{r.sentSpam}</p>
        </m.div>
        <button type="button" className="btn btn-quiet" onClick={() => setState("form")}>
          {r.again}
        </button>
        <button type="button" className="btn-link" onClick={toSignIn}>
          {r.backToSignIn}
        </button>
      </Frame>
    );
  }
  return (
    <Frame title={r.forgotTitle}>
      {off ? (
        <p className="form-error" role="alert">
          {r.failures.unavailable}
        </p>
      ) : (
        <form className="reset-fields" onSubmit={submit} noValidate>
          <p className="sso-note">{r.forgotLead}</p>
          <label className="field" htmlFor="f-email">
            <span className="field-label">{r.email}</span>
            <input
              id="f-email"
              name="email"
              type="email"
              autoComplete="email"
              autoFocus
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              aria-invalid={error ? true : undefined}
              required
            />
          </label>
          <div className="form-error" role="alert" aria-live="polite">
            {error && <p>{error}</p>}
          </div>
          <button className="btn btn-primary" type="submit" disabled={busy}>
            {busy ? r.sending : r.send}
          </button>
        </form>
      )}
      <button type="button" className="btn-link" onClick={toSignIn}>
        {r.backToSignIn}
      </button>
    </Frame>
  );
}

/** /reset?token=…: checks the link, asks for the new password twice, then sends the person to sign in. */
function Reset() {
  const r = useResetText();
  const { t } = useI18n();
  const [token] = useState(() => {
    const tok = resetToken(location.search, keptResetToken());
    // The link does not stay in the address bar or the history; a reload still finds it.
    keepResetToken(tok);
    if (location.search) history.replaceState(null, "", location.pathname);
    return tok;
  });
  const [state, setState] = useState<"checking" | "form" | "dead" | "done">(token ? "checking" : "dead");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<{ text: string; field?: string } | null>(null);

  useEffect(() => {
    if (!token) return;
    api.checkReset(token).then(
      () => setState("form"),
      (err) => {
        if (err instanceof ApiError && err.code === "reset_invalid") {
          keepResetToken(null);
          setState("dead");
        } else {
          // Rate limits and network trouble do not kill the link: show the form, the save will say.
          setState("form");
        }
      },
    );
  }, [token]);

  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    if (!token) return;
    const f = new FormData(e.currentTarget);
    const password = String(f.get("password") ?? "");
    const problem = passwordProblem(password, String(f.get("repeat") ?? ""));
    if (problem) {
      setError({ text: r.problems[problem], field: problem === "mismatch" ? "repeat" : "password" });
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await api.resetPassword(token, password);
      keepResetToken(null);
      setState("done");
    } catch (err) {
      if (!(err instanceof ApiError)) {
        setError({ text: r.failures.other });
      } else {
        const kind = resetFailure(err.code);
        if (kind === "dead") {
          keepResetToken(null);
          setState("dead");
        } else if (kind === "weak") {
          setError({ text: errorText(t, err), field: "password" });
        } else {
          setError({ text: r.failures[kind] ?? r.failures.other });
        }
      }
    } finally {
      setBusy(false);
    }
  }

  if (state === "checking") {
    return (
      <Frame title={r.resetTitle}>
        <p className="sso-note" aria-busy="true">
          {r.checking}
        </p>
      </Frame>
    );
  }
  if (state === "dead") {
    return (
      <Frame title={r.deadTitle}>
        <p className="reset-note" role="alert">
          {r.deadBody}
        </p>
        <a className="btn btn-primary" href="/forgot">
          {r.newLink}
        </a>
        <button type="button" className="btn-link" onClick={toSignIn}>
          {r.backToSignIn}
        </button>
      </Frame>
    );
  }
  if (state === "done") {
    return (
      <Frame title={r.doneTitle}>
        <m.p initial={{ opacity: 0, y: 6 }} animate={{ opacity: 1, y: 0 }} className="reset-note" role="status">
          {r.doneBody}
        </m.p>
        <button type="button" className="btn btn-primary" onClick={toSignIn} autoFocus>
          {r.signIn}
        </button>
      </Frame>
    );
  }
  return (
    <Frame title={r.resetTitle}>
      <form className="reset-fields" onSubmit={submit} noValidate>
        <p className="sso-note">{r.resetLead}</p>
        <label className="field" htmlFor="f-password">
          <span className="field-label">{r.password}</span>
          <input id="f-password" name="password" type="password" autoComplete="new-password" autoFocus aria-invalid={error?.field === "password" || undefined} required />
          <span className="field-hint">{r.hint}</span>
        </label>
        <label className="field" htmlFor="f-repeat">
          <span className="field-label">{r.repeat}</span>
          <input id="f-repeat" name="repeat" type="password" autoComplete="new-password" aria-invalid={error?.field === "repeat" || undefined} required />
        </label>
        <div className="form-error" role="alert" aria-live="polite">
          {error && <p>{error.text}</p>}
        </div>
        <button className="btn btn-primary" type="submit" disabled={busy}>
          {busy ? r.saving : r.save}
        </button>
      </form>
    </Frame>
  );
}
