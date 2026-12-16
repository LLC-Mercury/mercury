import { AnimatePresence, m } from "motion/react";
import { useState, type FormEvent } from "react";
import { api, type Flow, type FlowKind, type Orbit } from "../api";
import { errorText } from "../errors";
import { Link, orbitPath } from "../router";
import { useI18n } from "../i18n";

/** The orbit's flows, and a form to start one. */
export function Flows(props: { orbit: Orbit; flows: Flow[]; onOpen: (id: string) => void }) {
  const { orbit, flows, onOpen } = props;
  const { t, lang } = useI18n();
  const f = t.flows;
  const [kind, setKind] = useState<FlowKind>("flow");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const canEdit = orbit.role !== "viewer";
  const when = new Intl.DateTimeFormat(lang, { day: "numeric", month: "short" });

  async function create(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    // Read the form now: currentTarget is gone after the first await.
    const name = String(new FormData(e.currentTarget).get("name") ?? "");
    setBusy(true);
    setError(null);
    try {
      const settings = await api.settings(orbit.id).catch(() => null);
      const created = await api.createFlow(orbit.id, {
        name,
        kind,
        credential_id: settings?.default_credential_id || undefined,
        model: settings?.default_model || undefined,
        locale: lang,
      });
      onOpen(created.id);
    } catch (err) {
      setError(errorText(t, err));
      setBusy(false);
    }
  }

  return (
    <>
      <p className="lead section-lead">{f.lead}</p>
      {flows.length === 0 ? (
        <p className="muted empty-line">{f.empty}</p>
      ) : (
        <ul className="assistant-rows">
          <AnimatePresence initial={false}>
            {flows.map((fl) => (
              <m.li key={fl.id} layout initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }}>
                <Link className="assistant-row" to={orbitPath(orbit.id, "flows", fl.id)}>
                  <FlowMark kind={fl.kind} />
                  <span className="assistant-row-text">
                    <span className="assistant-row-name">{fl.name}</span>
                    <span className="muted">
                      {f.kind[fl.kind]}, {f.steps(fl.nodes)},{" "}
                      {fl.live ? (fl.changed ? `${f.live(fl.live.number)}, ${f.changed}` : f.live(fl.live.number)) : f.draft}
                    </span>
                  </span>
                  <span className="muted assistant-row-date">{when.format(new Date(fl.updated_at))}</span>
                </Link>
              </m.li>
            ))}
          </AnimatePresence>
        </ul>
      )}
      {canEdit && (
        <form className="inline-create flow-create" onSubmit={create} noValidate>
          <label className="field">
            <span className="field-label">{f.name}</span>
            <input name="name" maxLength={80} required placeholder={f.namePlaceholder} />
          </label>
          <fieldset className="flow-kinds">
            <legend className="sr-only">{f.kind.flow}</legend>
            {(["flow", "chat"] as const).map((k) => (
              <label key={k} className="flow-kind" data-on={kind === k || undefined}>
                <input type="radio" name="kind" value={k} checked={kind === k} onChange={() => setKind(k)} />
                <FlowMark kind={k} />
                <span>
                  <span className="flow-kind-name">{f.kind[k]}</span>
                  <span className="muted">{f.kindHint[k]}</span>
                </span>
              </label>
            ))}
          </fieldset>
          <button className="btn btn-primary" type="submit" disabled={busy}>
            {f.create}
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

/** Three linked beads: a flow; a speech tail on the last one for a chat flow. */
export function FlowMark({ kind }: { kind: FlowKind }) {
  return (
    <svg className="flow-mark" width="28" height="28" viewBox="0 0 28 28" aria-hidden="true">
      <path d="M6 8c6 0 6 12 12 12" fill="none" stroke="currentColor" strokeWidth="1.5" opacity="0.5" />
      <path d="M6 8h16" fill="none" stroke="currentColor" strokeWidth="1.5" opacity="0.5" />
      <circle cx="6" cy="8" r="3.2" className="flow-mark-bead" />
      <circle cx="22" cy="8" r="2.6" className="flow-mark-bead" />
      <circle cx="18" cy="20" r="3.2" className="flow-mark-bead is-end" />
      {kind === "chat" && <path d="M19.5 23l2.5 3v-4" fill="currentColor" opacity="0.6" />}
    </svg>
  );
}
