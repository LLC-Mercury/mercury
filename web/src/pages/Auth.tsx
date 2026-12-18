import { AnimatePresence, m } from "motion/react";
import { useEffect, useState, type FormEvent } from "react";
import { api, ApiError, type Account } from "../api";
import { MercuryMark } from "../components/MercuryMark";
import { useI18n } from "../i18n";
import { errorText } from "../errors";
import { cachedMeta, loadMeta, ssoStartURL, type SignInMeta } from "../signin";
import { useResetText } from "./resetStrings";
import { useSsoText } from "./ssoStrings";
import "./sso.css";

export function Auth(props: { onSignedIn: (a: Account) => void; allowSignup: boolean; presetEmail?: string; invite?: boolean }) {
  const { onSignedIn, allowSignup, presetEmail, invite } = props;
  const { t, lang } = useI18n();
  const [mode, setMode] = useState<"in" | "up">("in");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<{ text: string; field?: string } | null>(null);
  const sso = useSsoText();
  const reset = useResetText();
  const [meta, setMeta] = useState<SignInMeta | null>(cachedMeta);
  useEffect(() => {
    if (!meta) loadMeta().then(setMeta);
  }, [meta]);
  // Single sign-on sends people back with ?sso_error=code when it did not work out.
  useEffect(() => {
    const q = new URLSearchParams(location.search);
    const code = q.get("sso_error");
    if (!code) return;
    setError({ text: sso.errors[code] ?? sso.errors.failed });
    q.delete("sso_error");
    const rest = q.toString();
    history.replaceState(null, "", location.pathname + (rest ? `?${rest}` : ""));
  }, []); // eslint-disable-line react-hooks/exhaustive-deps
  const ssoLink = meta?.sso;
  const passwordLogin = meta?.password_login !== false;

  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const f = new FormData(e.currentTarget);
    const email = String(f.get("email") ?? "");
    const password = String(f.get("password") ?? "");
    // An empty field is told here, not by a round trip that answers "wrong email or password".
    const empty = !email.trim() ? "email" : !password ? "password" : null;
    if (mode === "in" && empty) {
      const field = (t.fields as Record<string, string>)[empty] ?? empty;
      setError({ text: `${t.errors.validation} «${field}»: ${t.reasons.required}.`, field: empty });
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const acc =
        mode === "in"
          ? await api.login({ email, password })
          : await api.register({
              email,
              password,
              name: String(f.get("name") ?? ""),
              locale: lang,
            });
      onSignedIn(acc);
    } catch (err) {
      setError({
        text: errorText(t, err),
        field: err instanceof ApiError ? err.field : undefined,
      });
    } finally {
      setBusy(false);
    }
  }

  const switchMode = () => {
    setMode(mode === "in" ? "up" : "in");
    setError(null);
  };

  return (
    <main className="auth">
      <section className="auth-mark" aria-hidden="false">
        <MercuryMark size={104} />
        <h1 className="wordmark">Mercury</h1>
        <p className="tagline">{t.tagline}</p>
      </section>

      <section className="auth-panel">
        <form className="auth-form" onSubmit={submit} noValidate>
          <h2>{mode === "in" || !passwordLogin ? t.signIn : t.signUp}</h2>

          {ssoLink && (
            <>
              <a className="btn btn-primary sso-button" href={ssoStartURL(ssoLink.url)}>
                {sso.signInWith(ssoLink.name)}
              </a>
              {passwordLogin ? (
                <div className="sso-divider" aria-hidden="true">
                  {sso.or}
                </div>
              ) : (
                <p className="sso-note">{sso.ssoOnly}</p>
              )}
            </>
          )}
          {!passwordLogin && (
            <div className="form-error" role="alert" aria-live="polite">
              {error && <p>{error.text}</p>}
            </div>
          )}
          {passwordLogin && (
            <>
              <AnimatePresence initial={false}>
                {mode === "up" && (
                  <m.div
                    key="name"
                    className="field-wrap"
                    initial={{ height: 0, opacity: 0 }}
                    animate={{ height: "auto", opacity: 1 }}
                    exit={{ height: 0, opacity: 0 }}
                    transition={{ duration: 0.22, ease: [0.2, 0.7, 0.2, 1] }}
                  >
                    <Field name="name" label={t.name} autoComplete="name" invalid={error?.field === "name"} />
                  </m.div>
                )}
              </AnimatePresence>
              <Field
                name="email"
                label={t.email}
                type="email"
                autoComplete="email"
                invalid={error?.field === "email"}
                defaultValue={presetEmail}
              />
              <Field
                name="password"
                label={t.password}
                type="password"
                autoComplete={mode === "in" ? "current-password" : "new-password"}
                hint={mode === "up" ? t.passwordHint : undefined}
                invalid={error?.field === "password"}
              />
              {mode === "in" && meta?.password_reset && (
                <a className="btn-link forgot-link" href="/forgot">
                  {reset.forgotLink}
                </a>
              )}

              <div className="form-error" role="alert" aria-live="polite">
                {error && (
                  <m.p initial={{ x: -6 }} animate={{ x: [6, -4, 2, 0] }} transition={{ duration: 0.3 }}>
                    {error.text}
                  </m.p>
                )}
              </div>

              <button className="btn btn-primary" type="submit" disabled={busy}>
                {busy ? (mode === "in" ? t.signingIn : t.creating) : mode === "in" ? t.signIn : t.signUp}
              </button>
              {(allowSignup || mode === "up") && (
                <button
                  type="button"
                  // The invite preview does not say whether the email has an account, so a newcomer
                  // must find "create" at once: a full button, not a small link.
                  className={invite && mode === "in" ? "btn btn-quiet" : "btn-link"}
                  onClick={switchMode}
                >
                  {mode === "in" ? (invite ? t.toSignUpInvite : t.toSignUp) : t.toSignIn}
                </button>
              )}
            </>
          )}
        </form>
      </section>
    </main>
  );
}

function Field(props: {
  name: string;
  label: string;
  type?: string;
  autoComplete?: string;
  hint?: string;
  invalid?: boolean;
  defaultValue?: string;
}) {
  const id = `f-${props.name}`;
  return (
    <label className="field" htmlFor={id}>
      <span className="field-label">{props.label}</span>
      <input
        id={id}
        name={props.name}
        type={props.type ?? "text"}
        autoComplete={props.autoComplete}
        defaultValue={props.defaultValue}
        aria-invalid={props.invalid || undefined}
        aria-describedby={props.hint ? `${id}-hint` : undefined}
        required
      />
      {props.hint && (
        <span id={`${id}-hint`} className="field-hint">
          {props.hint}
        </span>
      )}
    </label>
  );
}
