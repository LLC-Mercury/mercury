import { useCallback, useEffect, useState, type FormEvent } from "react";
import { type Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { pluginsApi, type PluginSettings } from "./pluginsApi";
import { canInstall, INSTALL_POLICIES, sameSettings } from "./pluginsModel";
import { usePluginsText } from "./pluginsStrings";
import "./plugins.css";

/**
 * "Права на плагины" / "Plugin permissions": who installs, updates and removes
 * plugins, and who may use plugin debugging. Every member sees the settings;
 * only an owner changes them. Props: the current orbit (its `role` says what
 * the viewer may do).
 */
export function PluginPermissions({ orbit }: { orbit: Orbit }) {
  const { t } = useI18n();
  const s = usePluginsText();
  const [saved, setSaved] = useState<PluginSettings | null>(null);
  const [form, setForm] = useState<PluginSettings | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [ok, setOk] = useState(false);
  const [busy, setBusy] = useState(false);
  const owner = orbit.role === "owner";

  const load = useCallback(async () => {
    try {
      const r = await pluginsApi.settings(orbit.id);
      setSaved(r);
      setForm(r);
      setError(null);
    } catch (e) {
      setError(errorText(t, e));
    }
  }, [orbit.id, t]);

  useEffect(() => {
    setSaved(null);
    setForm(null);
    void load();
  }, [load]);

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (!form) return;
    setBusy(true);
    setError(null);
    setOk(false);
    try {
      const r = await pluginsApi.saveSettings(orbit.id, form);
      setSaved(r);
      setForm(r);
      setOk(true);
    } catch (err) {
      setError(errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  const dirty = !!saved && !!form && !sameSettings(saved, form);
  const turnsDebugOff = !!saved && !!form && saved.debug_policy !== "off" && form.debug_policy === "off";
  const mine = saved ? canInstall(orbit.role, saved.install_policy) : false;

  return (
    <section className="plg-section" aria-labelledby="pp-title">
      <h3 id="pp-title">{s.perm.title}</h3>
      <p className="muted">{s.perm.lead}</p>
      {!saved && !error && <p className="muted">{s.common.loading}</p>}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {saved && form && (
        <form className="plg-form" onSubmit={submit}>
          {!owner && <p className="field-hint">{s.perm.ownerOnly}</p>}
          <fieldset className="plg-group" disabled={!owner || busy}>
            <legend>{s.perm.install}</legend>
            {INSTALL_POLICIES.map((p) => (
              <label className="plg-check" key={p}>
                <input
                  type="radio"
                  name="pp-install"
                  checked={form.install_policy === p}
                  onChange={() => {
                    setOk(false);
                    setForm({ ...form, install_policy: p });
                  }}
                />
                <span>
                  {s.perm.installOptions[p].title}
                  <span className="field-hint">{s.perm.installOptions[p].hint}</span>
                </span>
              </label>
            ))}
          </fieldset>
          <fieldset className="plg-group" disabled={!owner || busy}>
            <legend>{s.perm.debug}</legend>
            {(["off", "admins"] as const).map((p) => (
              <label className="plg-check" key={p}>
                <input
                  type="radio"
                  name="pp-debug"
                  checked={form.debug_policy === p}
                  onChange={() => {
                    setOk(false);
                    setForm({ ...form, debug_policy: p });
                  }}
                />
                <span>
                  {s.perm.debugOptions[p].title}
                  <span className="field-hint">{s.perm.debugOptions[p].hint}</span>
                </span>
              </label>
            ))}
          </fieldset>
          {turnsDebugOff && (
            <p className="plg-warn" role="status">
              {s.perm.debugOffWarn}
            </p>
          )}
          <p className="field-hint">
            {s.perm.now} {s.perm.roles[orbit.role] ?? orbit.role} {mine ? s.perm.youInstall : s.perm.youCannot}.
          </p>
          {owner && (
            <div className="row-actions">
              <button className="btn btn-primary" type="submit" disabled={busy || !dirty}>
                {s.common.save}
              </button>
              {ok && (
                <span className="plg-ok" role="status">
                  {s.common.saved}
                </span>
              )}
            </div>
          )}
        </form>
      )}
    </section>
  );
}
