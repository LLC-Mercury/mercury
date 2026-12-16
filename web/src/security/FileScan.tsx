import { useCallback, useEffect, useState, type FormEvent } from "react";
import { type Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { securityApi, type BlockedFile, type FileScanState } from "./securityApi";
import { useSecurityText } from "./securityStrings";
import "./security.css";

/**
 * "Проверка файлов" / "File scan": the orbit's file security settings and the
 * list of recently blocked files. For the Integrations section; admins and
 * owners only (anyone else gets a note).
 */
export function FileScan({ orbit }: { orbit: Orbit }) {
  const { t, lang } = useI18n();
  const s = useSecurityText().scan;
  const rules = useSecurityText().rules;
  const [state, setState] = useState<FileScanState | null>(null);
  const [form, setForm] = useState<FileScanState["settings"] | null>(null);
  const [blocked, setBlocked] = useState<BlockedFile[]>([]);
  const [forbidden, setForbidden] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [saved, setSaved] = useState(false);
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    try {
      const r = await securityApi.fileScan(orbit.id);
      setState(r);
      setForm((f) => f ?? r.settings);
      setBlocked(r.blocked);
      setError(null);
    } catch (e) {
      if ((e as { status?: number }).status === 403) setForbidden(true);
      else setError(errorText(t, e));
    }
  }, [orbit.id, t]);

  useEffect(() => {
    setForm(null);
    setForbidden(false);
    void load();
  }, [load]);

  if (forbidden) {
    return (
      <section className="sec-section" aria-labelledby="fs-title">
        <h3 id="fs-title">{s.title}</h3>
        <p className="muted">{s.adminOnly}</p>
      </section>
    );
  }

  const when = new Intl.DateTimeFormat(lang, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
  const clam = state?.clamav;
  const avUsable = clam?.state !== "not_configured";
  const dirty = !!state && !!form && JSON.stringify(state.settings) !== JSON.stringify(form);

  async function save(e: FormEvent) {
    e.preventDefault();
    if (!form) return;
    setBusy(true);
    setError(null);
    setSaved(false);
    try {
      const r = await securityApi.saveFileScan(orbit.id, form);
      setState((st) => (st ? { ...st, settings: r.settings } : st));
      setSaved(true);
    } catch (err) {
      setError(errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="sec-section" aria-labelledby="fs-title">
      <h3 id="fs-title">{s.title}</h3>
      <p className="muted">{s.lead}</p>
      {!state && !error && <p className="muted">{s.loading}</p>}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {state && form && (
        <form className="sec-form" onSubmit={save}>
          <div>
            <strong>{s.always}</strong>
            <ul className="sec-always">
              {s.alwaysList.map((x) => (
                <li key={x}>{x}</li>
              ))}
            </ul>
          </div>

          <fieldset className="sec-point">
            <legend>{s.optional}</legend>
            <label className="sec-check">
              <input
                type="checkbox"
                checked={form.block_macros}
                onChange={(e) => {
                  setSaved(false);
                  setForm({ ...form, block_macros: e.target.checked });
                }}
              />
              <span>
                {s.macros}
                <span className="field-hint">{s.macrosHint}</span>
              </span>
            </label>
            <label className="sec-check">
              <input
                type="checkbox"
                checked={form.clamav && avUsable}
                disabled={!avUsable}
                onChange={(e) => {
                  setSaved(false);
                  setForm({ ...form, clamav: e.target.checked });
                }}
              />
              <span>
                {s.av}
                <span className="field-hint">{s.avHint}</span>
              </span>
            </label>
          </fieldset>

          <div className="sec-clam" role="status">
            <strong>{s.clamav}:</strong>{" "}
            <span className={`sec-badge sec-badge-${clam?.state}`}>{s.status[clam?.state ?? "not_configured"]}</span>
            {clam?.version && <span className="muted"> {clam.version}</span>}
            {clam?.state === "not_configured" && <p className="field-hint">{s.notConfigured}</p>}
            {clam?.state === "error" && <p className="field-hint">{s.errorHint}</p>}
          </div>

          {avUsable && (
            <fieldset className="sec-point">
              <legend>{s.failMode}</legend>
              {(["open", "closed"] as const).map((m) => (
                <label className="sec-check" key={m}>
                  <input
                    type="radio"
                    name="fs-fail"
                    checked={form.fail_mode === m}
                    onChange={() => {
                      setSaved(false);
                      setForm({ ...form, fail_mode: m });
                    }}
                  />
                  <span>
                    {m === "open" ? s.failOpen : s.failClosed}
                    <span className="field-hint">{m === "open" ? s.failOpenHint : s.failClosedHint}</span>
                  </span>
                </label>
              ))}
            </fieldset>
          )}

          <div className="row-actions">
            <button className="btn btn-primary" type="submit" disabled={busy || !dirty}>
              {s.save}
            </button>
            {saved && (
              <span className="sec-ok" role="status">
                {s.saved}
              </span>
            )}
          </div>
        </form>
      )}

      {state && (
        <div className="sec-blocked">
          <div className="sec-blocked-head">
            <h4>{s.blocked}</h4>
            <button
              className="btn-text"
              onClick={async () => {
                try {
                  setBlocked((await securityApi.blockedFiles(orbit.id)).data);
                } catch (e) {
                  setError(errorText(t, e));
                }
              }}
            >
              {s.refresh}
            </button>
          </div>
          <p className="field-hint">{s.blockedLead}</p>
          {blocked.length === 0 ? (
            <p className="muted">{s.none}</p>
          ) : (
            <div className="sec-table-wrap">
              <table className="sec-table">
                <thead>
                  <tr>
                    <th scope="col">{s.file}</th>
                    <th scope="col">{s.who}</th>
                    <th scope="col">{s.when}</th>
                    <th scope="col">{s.reason}</th>
                  </tr>
                </thead>
                <tbody>
                  {blocked.map((b) => (
                    <tr key={b.id}>
                      <td>
                        <span className="sec-fname" title={b.file_name}>
                          {b.file_name}
                        </span>
                        <span className="field-hint">{s.sources[b.source] ?? b.source}</span>
                      </td>
                      <td>{b.actor_name || s.system}</td>
                      <td>{when.format(new Date(b.created_at))}</td>
                      <td>{rules[b.rule] ?? b.reason}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      )}
    </section>
  );
}
