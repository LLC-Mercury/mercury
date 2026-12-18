// The page a «Ждать человека» step's link opens: one form, answered once, no sign-in.
import { AnimatePresence, m } from "motion/react";
import { useEffect, useMemo, useRef, useState, type CSSProperties, type FormEvent, type ReactNode } from "react";
import { ApiError } from "../api";
import { brandVars } from "../branding/brandModel";
import { BrandMark, PoweredBy } from "../branding/PublicBrandMark";
import { MercuryMark } from "../components/MercuryMark";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { useTheme } from "../theme";
import { waitClient, type WaitPage as Info } from "./client";
import { collectValues, fieldError, FormField } from "./FormFields";
import { useLaunchText } from "./strings";

type State =
  | { kind: "loading" }
  | { kind: "missing" }
  | { kind: "limited" }
  | { kind: "form"; info: Info }
  | { kind: "thanks"; info: Info }
  | { kind: "closed"; status: "answered" | "expired" | "cancelled"; info?: Info };

export function WaitPage({ token }: { token: string }) {
  useTheme(); // the saved light or dark choice, with no top bar to change it
  const lt = useLaunchText();
  const client = useMemo(() => waitClient(token), [token]);
  const [state, setState] = useState<State>({ kind: "loading" });

  const show = (info: Info) => {
    document.title = info.title || info.flow_name || "Mercury";
    setState(info.status === "waiting" ? { kind: "form", info } : { kind: "closed", status: info.status, info });
  };

  const load = () => {
    setState({ kind: "loading" });
    client.info().then(show, (e) => setState(e instanceof ApiError && e.status === 429 ? { kind: "limited" } : { kind: "missing" }));
  };
  useEffect(load, [client]); // eslint-disable-line react-hooks/exhaustive-deps

  if (state.kind === "loading") {
    return (
      <div className="splash" aria-busy="true">
        <MercuryMark size={72} />
      </div>
    );
  }
  if (state.kind === "form") {
    return (
      <Shell info={state.info}>
        <WaitForm
          info={state.info}
          client={client}
          onSent={() => setState({ kind: "thanks", info: state.info })}
          onClosed={() =>
            // Ask which way the form closed: answered elsewhere, expired or cancelled.
            client.info().then(
              (info) => setState({ kind: "closed", status: info.status === "waiting" ? "answered" : info.status, info }),
              () => setState({ kind: "closed", status: "answered", info: state.info }),
            )
          }
        />
      </Shell>
    );
  }
  const [title, hint] =
    state.kind === "thanks"
      ? [lt.waitThanks, lt.waitThanksHint]
      : state.kind === "missing"
        ? [lt.waitNotFound, lt.waitNotFoundHint]
        : state.kind === "limited"
          ? [lt.waitRateLimited, ""]
          : state.status === "expired"
            ? [lt.waitExpired, lt.waitExpiredHint]
            : state.status === "cancelled"
              ? [lt.waitCancelled, lt.waitCancelledHint]
              : [lt.waitAnswered, lt.waitAnsweredHint];
  const info = state.kind === "thanks" || state.kind === "closed" ? state.info : undefined;
  return (
    <main className="public-gone wait-done" data-state={state.kind === "closed" ? state.status : state.kind} style={brandVars(info?.brand) as CSSProperties}>
      <m.div className="wait-done-mark" initial={{ scale: 0.9, opacity: 0 }} animate={{ scale: 1, opacity: 1 }} transition={{ type: "spring", stiffness: 260, damping: 22 }}>
        {state.kind === "thanks" ? <Check /> : info?.brand?.logo_url ? <BrandMark brand={info.brand} className="wait-logo wait-logo-big" /> : <MercuryMark size={72} />}
      </m.div>
      {info?.title && <p className="wait-flow">{info.flow_name ? `${info.flow_name} · ${info.title}` : info.title}</p>}
      <h1 role={state.kind === "thanks" ? "status" : undefined}>{title}</h1>
      {hint && <p className="muted">{hint}</p>}
      {state.kind === "limited" && (
        <button className="btn btn-primary" onClick={load}>
          {lt.waitRetry}
        </button>
      )}
    </main>
  );
}

function Shell({ info, children }: { info: Info; children: ReactNode }) {
  const lt = useLaunchText();
  const now = useNow();
  const left = new Date(info.expires_at).getTime() - now;
  return (
    <main className="public-page wait-page" style={brandVars(info.brand) as CSSProperties}>
      <div className="wait-shell">
        <header className="wait-public-head">
          {(info.brand?.logo_url || info.brand?.name) && (
            <div className="wait-brand">
              <BrandMark brand={info.brand} className="wait-logo" />
              {info.brand.name && <span>{info.brand.name}</span>}
            </div>
          )}
          {info.flow_name && <p className="wait-flow">{info.flow_name}</p>}
          <h1>{info.title}</h1>
          {Number.isFinite(left) && (
            <p className="wait-expiry" data-soon={left < 3600000 || undefined}>
              <span className="wait-dot" aria-hidden="true" />
              {lt.timeLeft(left)}
            </p>
          )}
        </header>
        {/* Plain text: React escapes it, CSS keeps the line breaks. */}
        {info.message && <div className="wait-message">{info.message}</div>}
        {children}
        <PoweredBy show={!info.brand?.hide_label} className="public-foot wait-foot" />
      </div>
    </main>
  );
}

function WaitForm({ info, client, onSent, onClosed }: { info: Info; client: ReturnType<typeof waitClient>; onSent: () => void; onClosed: () => void }) {
  const lt = useLaunchText();
  const { t } = useI18n();
  const fields = info.fields ?? [];
  const [values, setValues] = useState<Record<string, unknown>>({});
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const form = useRef<HTMLFormElement>(null);
  const [focusBad, setFocusBad] = useState(0);

  // After a failed check, take the person to the first field to fix.
  useEffect(() => {
    if (focusBad) form.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [focusBad]);

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (busy) return;
    const r = collectValues(fields, values, { required: lt.waitRequired, badJson: lt.waitBadJson });
    setErrors(r.errors);
    setError(null);
    if (Object.keys(r.errors).length) {
      setError(lt.waitFixFields);
      setFocusBad((x) => x + 1);
      return;
    }
    setBusy(true);
    try {
      await client.answer(r.values);
      onSent();
    } catch (err) {
      const fe = fieldError(t, err);
      if (fe && fields.some((f) => f.name === fe.name)) {
        setErrors({ [fe.name]: fe.text });
        setError(lt.waitFixFields);
        setFocusBad((x) => x + 1);
      } else if (err instanceof ApiError && (err.status === 409 || err.code === "wait_closed")) onClosed();
      else if (err instanceof ApiError && err.status === 429) setError(lt.waitRateLimited);
      else setError(errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <form ref={form} className="public-fields wait-public-form" onSubmit={submit} noValidate>
      {fields.map((f) => (
        <FormField
          key={f.name}
          f={f}
          value={values[f.name]}
          bad={false}
          error={errors[f.name]}
          onChange={(v) => {
            setValues((x) => ({ ...x, [f.name]: v }));
            if (errors[f.name]) {
              const rest = Object.fromEntries(Object.entries(errors).filter(([k]) => k !== f.name));
              setErrors(rest);
              // The summary goes with the last marked field.
              if (Object.keys(rest).length === 0 && error === lt.waitFixFields) setError(null);
            }
          }}
        />
      ))}
      <AnimatePresence>
        {error && (
          <m.p className="form-error" role="alert" initial={{ opacity: 0, y: -4 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0 }}>
            {error}
          </m.p>
        )}
      </AnimatePresence>
      <button type="submit" className="btn btn-primary wait-submit" disabled={busy} aria-busy={busy || undefined}>
        {busy ? lt.waitSending : info.submit_label || lt.waitSubmit}
      </button>
    </form>
  );
}

function useNow(): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const id = window.setInterval(() => setNow(Date.now()), 30000);
    return () => window.clearInterval(id);
  }, []);
  return now;
}

function Check() {
  return (
    <svg width="72" height="72" viewBox="0 0 72 72" aria-hidden="true" className="wait-check">
      <circle cx="36" cy="36" r="30" fill="none" stroke="currentColor" strokeWidth="3" opacity="0.25" />
      <m.path
        d="M24 37.5 32.5 46 49 28"
        fill="none"
        stroke="currentColor"
        strokeWidth="4"
        strokeLinecap="round"
        strokeLinejoin="round"
        initial={{ pathLength: 0 }}
        animate={{ pathLength: 1 }}
        transition={{ duration: 0.45, delay: 0.1, ease: "easeOut" }}
      />
    </svg>
  );
}
