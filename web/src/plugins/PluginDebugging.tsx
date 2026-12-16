import { useCallback, useEffect, useState, type FormEvent } from "react";
import { type Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { CopyButton } from "./CopyButton";
import { pluginsApi, type DebugCall, type DebugPlugin, type DebugState } from "./pluginsApi";
import { debugCommands, hoursLeft, lifetimeChoices } from "./pluginsModel";
import { usePluginsText } from "./pluginsStrings";
import "./plugins.css";

/**
 * "Отладка плагинов" / "Plugin debugging": debug keys (create, copy once,
 * revoke), the active debug plugins, the calls of a debug plugin with the
 * plugin's own log, and copyable mercuryctl instructions. Admins and owners
 * only (anyone else gets a note). Props: the current orbit.
 */
export function PluginDebugging({ orbit }: { orbit: Orbit }) {
  const { t, lang } = useI18n();
  const s = usePluginsText();
  const d = s.dbg;
  const [state, setState] = useState<DebugState | null>(null);
  const [forbidden, setForbidden] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [name, setName] = useState("");
  const [hours, setHours] = useState(24);
  const [busy, setBusy] = useState(false);
  const [issued, setIssued] = useState<{ secret: string; name: string } | null>(null);
  const [open, setOpen] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      const r = await pluginsApi.debug(orbit.id);
      setState(r);
      setHours((h) => (r.limits.max_hours >= h ? h : r.limits.max_hours));
      setError(null);
    } catch (e) {
      if ((e as { status?: number }).status === 403) setForbidden(true);
      else setError(errorText(t, e));
    }
  }, [orbit.id, t]);

  useEffect(() => {
    setState(null);
    setForbidden(false);
    setIssued(null);
    setOpen(null);
    void load();
  }, [load]);

  if (forbidden) {
    return (
      <section className="plg-section" aria-labelledby="pd-title">
        <h3 id="pd-title">{d.title}</h3>
        <p className="muted">{s.common.adminOnly}</p>
      </section>
    );
  }

  const when = new Intl.DateTimeFormat(lang, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
  const debugOn = state?.settings.debug_policy === "admins";
  const full = !!state && state.keys.length >= state.limits.keys;

  async function create(e: FormEvent) {
    e.preventDefault();
    if (!name.trim()) return;
    setBusy(true);
    setError(null);
    try {
      const r = await pluginsApi.createKey(orbit.id, name.trim(), hours);
      setIssued({ secret: r.secret, name: r.key.name });
      setName("");
      await load();
    } catch (err) {
      setError(errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  async function revoke(id: string, keyName: string) {
    if (!window.confirm(d.confirmRevoke.replace("{name}", keyName))) return;
    setError(null);
    try {
      await pluginsApi.revokeKey(orbit.id, id);
      setIssued(null);
      await load();
    } catch (err) {
      setError(errorText(t, err));
    }
  }

  const url = window.location.origin;
  const cmds = debugCommands(url, issued?.secret ?? "mdk-…");

  return (
    <section className="plg-section" aria-labelledby="pd-title">
      <h3 id="pd-title">{d.title}</h3>
      <p className="muted">{d.lead}</p>
      {!state && !error && <p className="muted">{s.common.loading}</p>}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {state && !debugOn && <p className="plg-warn">{d.off}</p>}

      {state && debugOn && (
        <>
          <h4>{d.keys}</h4>
          <p className="field-hint">{d.keysLead(state.limits.keys, state.limits.max_hours)}</p>

          {issued && (
            <div className="plg-secret" role="status">
              <strong>
                {d.newKey}: {issued.name}
              </strong>
              <div className="plg-code">
                <code>{issued.secret}</code>
                <CopyButton text={issued.secret} />
              </div>
              <p className="field-hint">{d.shownOnce}</p>
              <div className="row-actions">
                <button className="btn" onClick={() => setIssued(null)}>
                  {d.done}
                </button>
              </div>
            </div>
          )}

          {state.keys.length === 0 ? (
            <p className="muted">{d.noKeys}</p>
          ) : (
            <ul className="plg-list">
              {state.keys.map((k) => (
                <li key={k.id}>
                  <div className="plg-head">
                    <div className="plg-main">
                      <strong>{k.name}</strong> <code>…{k.hint}</code>
                      <p className="plg-meta muted">
                        {d.expires} {when.format(new Date(k.expires_at))} ({d.left(hoursLeft(k))}) ·{" "}
                        {k.last_used_at ? `${d.lastUsed} ${when.format(new Date(k.last_used_at))}` : s.common.never}
                      </p>
                    </div>
                    <div className="plg-actions">
                      <button className="btn-text" onClick={() => revoke(k.id, k.name)}>
                        {d.revoke}
                      </button>
                    </div>
                  </div>
                </li>
              ))}
            </ul>
          )}

          {!full && (
            <form className="plg-form" onSubmit={create}>
              <div className="plg-grid">
                <div>
                  <label htmlFor="pd-name">{d.name}</label>
                  <input id="pd-name" value={name} maxLength={80} onChange={(e) => setName(e.target.value)} required />
                  <span className="field-hint">{d.nameHint}</span>
                </div>
                <div>
                  <label htmlFor="pd-hours">{d.lifetime}</label>
                  <select id="pd-hours" value={hours} onChange={(e) => setHours(Number(e.target.value))}>
                    {lifetimeChoices(state.limits.max_hours).map((h) => (
                      <option key={h} value={h}>
                        {d.hours(h)}
                      </option>
                    ))}
                  </select>
                </div>
              </div>
              <div className="row-actions">
                <button className="btn btn-primary" type="submit" disabled={busy || !name.trim()}>
                  {busy ? d.creating : d.create}
                </button>
              </div>
            </form>
          )}
        </>
      )}

      {state && (
        <div className="plg-sub">
          <h4>{d.plugins}</h4>
          <p className="field-hint">{d.onlyConsole}</p>
          {state.plugins.length === 0 ? (
            <p className="muted">{d.noPlugins}</p>
          ) : (
            <ul className="plg-list">
              {state.plugins.map((p) => (
                <li key={p.connector_id}>
                  <DebugPluginRow
                    orbitId={orbit.id}
                    plugin={p}
                    open={open === p.connector_id}
                    onToggle={() => setOpen(open === p.connector_id ? null : p.connector_id)}
                  />
                </li>
              ))}
            </ul>
          )}
        </div>
      )}

      <div className="plg-sub">
        <h4>{d.cli}</h4>
        <p className="field-hint">{d.cliLead}</p>
        <p className="plg-meta">{d.cliOnce}</p>
        <div className="plg-code">
          <pre>{cmds.once}</pre>
          <CopyButton text={cmds.once} />
        </div>
        <p className="plg-meta">{d.cliWatch}</p>
        <div className="plg-code">
          <pre>{cmds.watch}</pre>
          <CopyButton text={cmds.watch} />
        </div>
        <p className="field-hint">{d.cliConfig}</p>
      </div>
    </section>
  );
}

function DebugPluginRow({ orbitId, plugin, open, onToggle }: { orbitId: string; plugin: DebugPlugin; open: boolean; onToggle: () => void }) {
  const { t, lang } = useI18n();
  const text = usePluginsText();
  const d = text.dbg;
  const refreshLabel = text.common.refresh;
  const [calls, setCalls] = useState<DebugCall[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const when = new Intl.DateTimeFormat(lang, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit", second: "2-digit" });

  const load = useCallback(async () => {
    try {
      setCalls((await pluginsApi.debugCalls(orbitId, plugin.connector_id)).data);
      setError(null);
    } catch (e) {
      setError(errorText(t, e));
    }
  }, [orbitId, plugin.connector_id, t]);

  useEffect(() => {
    if (open) void load();
  }, [open, load]);

  return (
    <>
      <div className="plg-head">
        <div className="plg-main">
          <strong>{plugin.name}</strong>
          <span className="plg-badge plg-badge-debug">{d.debugBadge}</span>
          <p className="plg-meta muted">
            {d.key}: {plugin.key_name} · {d.tools}: {plugin.tools.join(", ")} · {d.updated} {when.format(new Date(plugin.updated_at))}
          </p>
        </div>
        <div className="plg-actions">
          <button className="btn-text" aria-expanded={open} onClick={onToggle}>
            {open ? d.hideCalls : d.showCalls}
          </button>
        </div>
      </div>
      {open && (
        <div className="plg-sub">
          <div className="plg-head">
            <h4>{d.calls}</h4>
            <button className="btn-text" onClick={() => void load()}>
              {refreshLabel}
            </button>
          </div>
          <p className="field-hint">{d.logsNote}</p>
          {error && (
            <p className="form-error" role="alert">
              {error}
            </p>
          )}
          {calls && calls.length === 0 && <p className="muted">{d.noCalls}</p>}
          {calls?.map((c) => (
            <details className="plg-call" key={c.id}>
              <summary>
                <code>{c.tool}</code> · {when.format(new Date(c.created_at))} · {c.duration_ms} {d.ms}
                {c.is_error && <span className="plg-status-bad"> · {d.error}</span>}
              </summary>
              <strong>{d.input}</strong>
              <pre>{c.input || "—"}</pre>
              <strong>{d.output}</strong>
              <pre>{c.output || "—"}</pre>
              {c.error && (
                <>
                  <strong>{d.error}</strong>
                  <pre>{c.error}</pre>
                </>
              )}
              {c.logs && (
                <>
                  <strong>{d.log}</strong>
                  <pre>{c.logs}</pre>
                </>
              )}
            </details>
          ))}
        </div>
      )}
    </>
  );
}
