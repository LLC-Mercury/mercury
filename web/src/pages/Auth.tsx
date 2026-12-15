import { AnimatePresence, m } from "motion/react";
import { useState, type FormEvent } from "react";
import { api, ApiError, type Account } from "../api";
import { Droplet } from "../components/Droplet";
import { useI18n } from "../i18n";
import { errorText } from "../errors";

export function Auth(props: { onSignedIn: (a: Account) => void; allowSignup: boolean; presetEmail?: string }) {
  const { onSignedIn, allowSignup, presetEmail } = props;
  const { t, lang } = useI18n();
  const [mode, setMode] = useState<"in" | "up">("in");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<{ text: string; field?: string } | null>(null);

  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const f = new FormData(e.currentTarget);
    const email = String(f.get("email") ?? "");
    const password = String(f.get("password") ?? "");
    setBusy(true);
    setError(null);
    try {
      const acc =
        mode === "in"
          ? await api.login({ email, password })
          : await api.register({ email, password, name: String(f.get("name") ?? ""), locale: lang });
      onSignedIn(acc);
    } catch (err) {
      setError({ text: errorText(t, err), field: err instanceof ApiError ? err.field : undefined });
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
        <Droplet size={340} />
        <h1 className="wordmark">Mercury</h1>
        <p className="tagline">{t.tagline}</p>
      </section>

      <section className="auth-panel">
        <form className="auth-form" onSubmit={submit} noValidate>
          <h2>{mode === "in" ? t.signIn : t.signUp}</h2>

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
          <Field name="email" label={t.email} type="email" autoComplete="email" invalid={error?.field === "email"} defaultValue={presetEmail} />
          <Field
            name="password"
            label={t.password}
            type="password"
            autoComplete={mode === "in" ? "current-password" : "new-password"}
            hint={mode === "up" ? t.passwordHint : undefined}
            invalid={error?.field === "password"}
          />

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
            <button type="button" className="btn-link" onClick={switchMode}>
              {mode === "in" ? t.toSignUp : t.toSignIn}
            </button>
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
