import { useState, type FormEvent } from "react";
import { api, type Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { useAccountText } from "./accountStrings";
import "./account.css";

/** Name and removal of an orbit. Admins rename; only the owner may delete. */
export function OrbitSettings({ orbit, onRenamed, onDeleted }: { orbit: Orbit; onRenamed: () => void; onDeleted: () => void }) {
  const { t } = useI18n();
  const at = useAccountText();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [saved, setSaved] = useState(false);
  const [typed, setTyped] = useState("");
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const isOwner = orbit.role === "owner";

  async function rename(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    setSaved(false);
    try {
      await api.renameOrbit(orbit.id, String(new FormData(e.currentTarget).get("name") ?? ""));
      setSaved(true);
      onRenamed();
    } catch (err) {
      setError(errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  async function remove(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    setBusy(true);
    setDeleteError(null);
    try {
      await api.deleteOrbit(orbit.id, typed);
      onDeleted();
    } catch (err) {
      setDeleteError(errorText(t, err));
      setBusy(false);
    }
  }

  return (
    <>
      <form className="settings-section" onSubmit={rename}>
        <h3>{at.renameTitle}</h3>
        <p className="lead">{at.renameLead}</p>
        <label className="field" htmlFor="orbit-rename">
          <span className="field-label">{t.orbitName}</span>
          {/* Keyed by the name, so a rename made elsewhere shows up here. */}
          <input id="orbit-rename" key={orbit.name} name="name" defaultValue={orbit.name} maxLength={100} required />
        </label>
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
        {saved && (
          <p className="account-ok" role="status">
            {at.saved}
          </p>
        )}
        <div className="row-actions">
          <button className="btn btn-primary" type="submit" disabled={busy}>
            {at.save}
          </button>
        </div>
      </form>

      <form className="settings-section settings-danger" onSubmit={remove}>
        <h3>{at.dangerTitle}</h3>
        <strong>{at.deleteTitle}</strong>
        <p className="lead">{at.deleteLead}</p>
        {isOwner ? (
          <>
            <label className="field" htmlFor="orbit-delete">
              <span className="field-label">{at.deleteConfirm(orbit.name)}</span>
              <input id="orbit-delete" value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" />
            </label>
            {deleteError && (
              <p className="form-error" role="alert">
                {deleteError}
              </p>
            )}
            <div className="row-actions">
              <button className="btn btn-danger" type="submit" disabled={busy || typed.trim() !== orbit.name}>
                {at.deleteButton}
              </button>
            </div>
          </>
        ) : (
          <p className="muted">{at.deleteOwnerOnly}</p>
        )}
      </form>
    </>
  );
}
