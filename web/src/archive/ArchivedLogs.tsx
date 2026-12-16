import { useCallback, useEffect, useState, type FormEvent } from "react";
import type { Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { archiveApi } from "./archiveApi";
import {
  ARCHIVE_CHOICES,
  archiveFileName,
  fileSize,
  LIVE_CHOICES,
  needsWarning,
  recordCount,
  settingsChanged,
  shortHash,
  sortFiles,
  type ArchiveFile,
  type LastRun,
  type Settings,
} from "./archiveModel";
import { archiveYears, useArchiveText } from "./archiveStrings";
import "./archive.css";

/**
 * "Архив логов" / "Log archive": how long conversations, messages, flow runs
 * and traces stay in the database, the archive files (download, and delete
 * for the owner) and how the last daily run ended. For the workspace
 * settings dialog; owners and admins only, anyone else gets a note.
 *
 * Props: orbit (the current orbit; its role decides what the page offers).
 */
export function ArchivedLogs({ orbit }: { orbit: Orbit }) {
  const { t, lang } = useI18n();
  const s = useArchiveText();
  const isOwner = orbit.role === "owner";
  const [saved, setSaved] = useState<Settings | null>(null);
  const [form, setForm] = useState<Settings>({ live_days: 0, archive_days: 0 });
  const [last, setLast] = useState<LastRun | null>(null);
  const [files, setFiles] = useState<ArchiveFile[]>([]);
  const [forbidden, setForbidden] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [ok, setOk] = useState(false);
  const [busy, setBusy] = useState(false);
  const [downloading, setDownloading] = useState<string | null>(null);

  const load = useCallback(
    async (keepForm: boolean) => {
      try {
        const [st, list] = await Promise.all([archiveApi.get(orbit.id), archiveApi.files(orbit.id)]);
        setSaved(st.settings);
        if (!keepForm) setForm(st.settings);
        setLast(st.last_run);
        setFiles(sortFiles(list.data));
        setError(null);
      } catch (e) {
        if ((e as { status?: number }).status === 403) setForbidden(true);
        else setError(errorText(t, e));
      }
    },
    [orbit.id, t],
  );

  useEffect(() => {
    setSaved(null);
    setForbidden(false);
    void load(false);
  }, [load]);

  if (forbidden || orbit.role === "editor" || orbit.role === "viewer") {
    return (
      <section className="arc-section" aria-labelledby="arc-title">
        <h3 id="arc-title">{s.title}</h3>
        <p className="muted">{s.adminOnly}</p>
      </section>
    );
  }

  const when = new Intl.DateTimeFormat(lang, { day: "numeric", month: "short", year: "numeric", hour: "2-digit", minute: "2-digit" });
  const dirty = !!saved && settingsChanged(saved, form);

  async function save(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    setOk(false);
    try {
      const st = await archiveApi.save(orbit.id, form);
      setSaved(st.settings);
      setForm(st.settings);
      setLast(st.last_run);
      setOk(true);
    } catch (err) {
      setError(errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  async function download(f: ArchiveFile) {
    setDownloading(f.id);
    setError(null);
    try {
      await archiveApi.download(orbit.id, f.id, archiveFileName(f));
    } catch (err) {
      setError(errorText(t, err));
    } finally {
      setDownloading(null);
    }
  }

  async function remove(f: ArchiveFile) {
    if (!window.confirm(s.delConfirm(f.day))) return;
    setError(null);
    try {
      await archiveApi.remove(orbit.id, f.id);
      setFiles((list) => list.filter((x) => x.id !== f.id));
    } catch (err) {
      setError(errorText(t, err));
    }
  }

  return (
    <section className="arc-section" aria-labelledby="arc-title">
      <div>
        <h3 id="arc-title">{s.title}</h3>
        <p className="muted">{s.lead}</p>
      </div>

      {!saved && !error && <p className="muted">{s.loading}</p>}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}

      {saved && (
        <form className="arc-form" onSubmit={save}>
          <label className="field">
            <span className="field-label">{s.keep}</span>
            <select
              value={form.live_days}
              onChange={(e) => {
                setOk(false);
                setForm({ ...form, live_days: Number(e.target.value) });
              }}
            >
              {LIVE_CHOICES.map((d) => (
                <option key={d} value={d}>
                  {d === 0 ? s.keepForever : s.keepDays(d)}
                </option>
              ))}
            </select>
            <span className="field-hint">{s.keepHint}</span>
          </label>
          {needsWarning(form.live_days) && <p className="arc-warn">{s.warn}</p>}

          <label className="field">
            <span className="field-label">{s.expire}</span>
            <select
              value={form.archive_days}
              onChange={(e) => {
                setOk(false);
                setForm({ ...form, archive_days: Number(e.target.value) });
              }}
            >
              {ARCHIVE_CHOICES.map((d) => (
                <option key={d} value={d}>
                  {d === 0 ? s.expireNever : archiveYears(d, lang)}
                </option>
              ))}
              {!(ARCHIVE_CHOICES as readonly number[]).includes(form.archive_days) && (
                <option value={form.archive_days}>{archiveYears(form.archive_days, lang)}</option>
              )}
            </select>
            <span className="field-hint">{s.expireHint}</span>
          </label>

          <div className="row-actions">
            <button className="btn btn-primary" type="submit" disabled={busy || !dirty}>
              {s.save}
            </button>
            {ok && (
              <span className="brand-ok" role="status">
                {s.saved}
              </span>
            )}
          </div>
        </form>
      )}

      {saved && (
        <div className="arc-last" role="status">
          <strong>{s.lastRun}</strong>
          {last?.at ? (
            <>
              <span>
                {when.format(new Date(last.at))}
                <span className="arc-badge" data-status={last.status}>
                  {last.status === "error" ? s.runError : s.runOk}
                </span>
              </span>
              <span className="muted">{s.runSummary(last.archives, last.records)}</span>
              {last.status === "error" && last.error && <span className="form-error">{last.error}</span>}
            </>
          ) : (
            <span className="muted">{s.neverRun}</span>
          )}
        </div>
      )}

      {saved && (
        <div>
          <div className="arc-head">
            <h4>{s.filesTitle}</h4>
            <button className="btn-text" type="button" onClick={() => void load(true)}>
              {s.refresh}
            </button>
          </div>
          <p className="field-hint">{s.format}</p>
          {files.length === 0 ? (
            <p className="muted">{s.noFiles}</p>
          ) : (
            <div className="arc-table-wrap">
              <table className="arc-table">
                <thead>
                  <tr>
                    <th scope="col">{s.day}</th>
                    <th scope="col">{s.records}</th>
                    <th scope="col">{s.size}</th>
                    <th scope="col">{s.checksum}</th>
                    <th scope="col">
                      <span className="sr-only">{s.download}</span>
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {files.map((f) => (
                    <tr key={f.id}>
                      <td>
                        {f.day}
                        {f.part > 1 && <span className="field-hint"> {s.part(f.part)}</span>}
                      </td>
                      <td>
                        {recordCount(f)}
                        <span className="field-hint">{s.recordsLine(f.messages, f.flow_runs, f.node_runs)}</span>
                      </td>
                      <td>{fileSize(f.size)}</td>
                      <td>
                        <span className="arc-hash" title={f.sha256}>
                          {shortHash(f.sha256)}
                        </span>
                      </td>
                      <td>
                        <div className="arc-actions">
                          {f.state === "complete" ? (
                            <button className="btn-text" type="button" disabled={downloading === f.id} onClick={() => void download(f)}>
                              {downloading === f.id ? s.downloading : s.download}
                            </button>
                          ) : (
                            <span className="field-hint">{s.pending}</span>
                          )}
                          {isOwner && f.state === "complete" && (
                            <button className="btn-text arc-del" type="button" onClick={() => void remove(f)}>
                              {s.del}
                            </button>
                          )}
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          {!isOwner && files.length > 0 && <p className="field-hint">{s.delOwnerOnly}</p>}
        </div>
      )}
    </section>
  );
}
