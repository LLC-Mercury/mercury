import { AnimatePresence, m } from "motion/react";
import { useState, type FormEvent } from "react";
import { api, type Assistant, type Orbit, type Provider } from "../api";
import { errorText } from "../errors";
import { Link, orbitPath } from "../router";
import { useI18n } from "../i18n";
import { FirstRun } from "./FirstRun";

export function Assistants(props: {
  orbit: Orbit;
  assistants: Assistant[];
  providers: Provider[];
  /** False until the provider list has loaded, so the first-run card does not flash. */
  loaded: boolean;
  onOpen: (id: string) => void;
  onGoProviders: () => void;
  onProvidersChanged: () => void;
}) {
  const {
    orbit,
    assistants,
    providers,
    loaded,
    onOpen,
    onGoProviders,
    onProvidersChanged,
  } = props;
  const canManage = orbit.role === "owner" || orbit.role === "admin";
  // Stays on after the key is connected, until the assistant is created.
  const [firstRun, setFirstRun] = useState(false);
  const showFirstRun =
    canManage &&
    (firstRun || (loaded && providers.length === 0 && assistants.length === 0));
  const { t, lang } = useI18n();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const canEdit = orbit.role !== "viewer";
  const when = new Intl.DateTimeFormat(lang, {
    day: "numeric",
    month: "short",
  });

  async function create(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const a = await api.createAssistant(
        orbit.id,
        String(new FormData(e.currentTarget).get("name") ?? ""),
      );
      onOpen(a.id);
    } catch (err) {
      setError(errorText(t, err));
      setBusy(false);
    }
  }

  if (showFirstRun) {
    return (
      <FirstRun
        orbit={orbit}
        onConnected={() => {
          setFirstRun(true);
          onProvidersChanged();
        }}
        onDone={onOpen}
      />
    );
  }

  return (
    <>
      <p className="lead section-lead">{t.assistantsLead}</p>
      {loaded && providers.length === 0 && (
        <div className="nudge">
          <p>{t.needProviderFirst}</p>
          <button className="btn btn-quiet" onClick={onGoProviders}>
            {t.goToProviders}
          </button>
        </div>
      )}
      {assistants.length === 0 ? (
        <p className="muted empty-line">{t.noAssistants}</p>
      ) : (
        <ul className="assistant-rows">
          <AnimatePresence initial={false}>
            {assistants.map((a) => (
              <m.li
                key={a.id}
                layout
                initial={{ opacity: 0 }}
                animate={{ opacity: 1 }}
                exit={{ opacity: 0 }}
              >
                <Link className="assistant-row" to={orbitPath(orbit.id, "assistants", a.id)}>
                  <span
                    className="assistant-bead"
                    aria-hidden="true"
                    data-ready={Boolean(a.config.model) || undefined}
                  />
                  <span className="assistant-row-text">
                    <span className="assistant-row-name">{a.name}</span>
                    <span className="muted">
                      {a.config.model || t.notConfigured}
                    </span>
                  </span>
                  <span className="muted assistant-row-date">
                    {when.format(new Date(a.updated_at))}
                  </span>
                </Link>
              </m.li>
            ))}
          </AnimatePresence>
        </ul>
      )}
      {canEdit && (
        <form className="inline-create" onSubmit={create} noValidate>
          <label className="field">
            <span className="field-label">{t.assistantName}</span>
            <input
              name="name"
              maxLength={80}
              required
              placeholder={
                lang === "ru"
                  ? "Например, Поддержка клиентов"
                  : "For example, Customer support"
              }
            />
          </label>
          <button className="btn btn-primary" type="submit" disabled={busy}>
            {t.newAssistant}
          </button>
          {error && (
            <p className="form-error" role="alert">
              {error}
            </p>
          )}
        </form>
      )}
    </>
  );
}
