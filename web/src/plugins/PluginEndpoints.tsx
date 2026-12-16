import { useCallback, useEffect, useState } from "react";
import { type Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { AppIpPolicyCard } from "../security/AppIpPolicyCard";
import { CopyButton } from "./CopyButton";
import { pluginsApi, type EndpointCall, type EndpointItem, type EndpointList } from "./pluginsApi";
import { humanBytes, statusClass } from "./pluginsModel";
import { usePluginsText } from "./pluginsStrings";
import "./plugins.css";

/**
 * "Эндпоинты плагинов" / "Plugin endpoints": the HTTP endpoints the installed
 * plugins declare, with enable/disable, the address with copy, rotate, IP
 * restrictions and the recent calls. Admins and owners only (anyone else gets
 * a note). Props: the current orbit; onOpenPolicies, if given, is called by the
 * "Create a policy" link of the IP card so the host can open the IP policies page.
 */
export function PluginEndpoints({ orbit, onOpenPolicies }: { orbit: Orbit; onOpenPolicies?: () => void }) {
  const { t } = useI18n();
  const s = usePluginsText();
  const e = s.ep;
  const [list, setList] = useState<EndpointList | null>(null);
  const [forbidden, setForbidden] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      setList(await pluginsApi.endpoints(orbit.id));
      setError(null);
    } catch (err) {
      if ((err as { status?: number }).status === 403) setForbidden(true);
      else setError(errorText(t, err));
    }
  }, [orbit.id, t]);

  useEffect(() => {
    setList(null);
    setForbidden(false);
    void load();
  }, [load]);

  if (forbidden) {
    return (
      <section className="plg-section" aria-labelledby="pe-title">
        <h3 id="pe-title">{e.title}</h3>
        <p className="muted">{s.common.adminOnly}</p>
      </section>
    );
  }

  async function act(item: EndpointItem, action: "enable" | "disable" | "rotate") {
    const key = `${item.connector_id}/${item.name}`;
    if (action === "rotate" && !window.confirm(e.confirmRotate.replace("{name}", item.name))) return;
    if (action === "disable" && !window.confirm(e.confirmDisable.replace("{name}", item.name))) return;
    setBusy(key);
    setError(null);
    try {
      const r = await pluginsApi.endpointAction(orbit.id, item.connector_id, item.name, action);
      setList((cur) =>
        cur ? { ...cur, data: cur.data.map((x) => (x.connector_id === item.connector_id && x.name === item.name ? { ...x, ...r } : x)) } : cur,
      );
    } catch (err) {
      setError(errorText(t, err));
      await load();
    } finally {
      setBusy(null);
    }
  }

  const groups = new Map<string, EndpointItem[]>();
  for (const it of list?.data ?? []) groups.set(it.connector_id, [...(groups.get(it.connector_id) ?? []), it]);

  return (
    <section className="plg-section" aria-labelledby="pe-title">
      <h3 id="pe-title">{e.title}</h3>
      <p className="muted">{e.lead}</p>
      {!list && !error && <p className="muted">{s.common.loading}</p>}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {list && list.data.length === 0 && <p className="muted">{e.none}</p>}
      {[...groups.entries()].map(([cid, items]) => (
        <div className="plg-sub" key={cid}>
          <h4>
            {items[0].connector_name} <span className="muted">({e.plugin})</span>
          </h4>
          <ul className="plg-list">
            {items.map((it) => (
              <li key={it.name}>
                <EndpointRow orbit={orbit} item={it} busy={busy === `${it.connector_id}/${it.name}`} onAct={(a) => act(it, a)} onOpenPolicies={onOpenPolicies} />
              </li>
            ))}
          </ul>
        </div>
      ))}
      {list && list.data.length > 0 && <p className="field-hint">{e.limits(humanBytes(list.limits.body_bytes), list.limits.rate_per_minute)}</p>}
    </section>
  );
}

function EndpointRow(props: {
  orbit: Orbit;
  item: EndpointItem;
  busy: boolean;
  onAct: (a: "enable" | "disable" | "rotate") => void;
  onOpenPolicies?: () => void;
}) {
  const { orbit, item, busy, onAct, onOpenPolicies } = props;
  const { t, lang } = useI18n();
  const text = usePluginsText();
  const e = text.ep;
  const refreshLabel = text.common.refresh;
  const [showCalls, setShowCalls] = useState(false);
  const [showIp, setShowIp] = useState(false);
  const [calls, setCalls] = useState<EndpointCall[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const when = new Intl.DateTimeFormat(lang, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit", second: "2-digit" });

  const loadCalls = useCallback(async () => {
    if (!item.id) return;
    try {
      setCalls((await pluginsApi.endpointCalls(orbit.id, item.id)).data);
      setError(null);
    } catch (err) {
      setError(errorText(t, err));
    }
  }, [orbit.id, item.id, t]);

  useEffect(() => {
    if (showCalls) void loadCalls();
  }, [showCalls, loadCalls]);

  return (
    <>
      <div className="plg-head">
        <div className="plg-main">
          <strong>{item.name}</strong> <code>{item.method}</code>
          <span className={`plg-badge${item.enabled ? " plg-badge-on" : ""}`}>{item.enabled ? e.on : e.off}</span>
          {item.description && <p className="plg-meta muted">{item.description}</p>}
        </div>
        <div className="plg-actions">
          {item.enabled ? (
            <>
              <button className="btn-text" disabled={busy} onClick={() => onAct("rotate")}>
                {e.rotate}
              </button>
              <button className="btn-text" disabled={busy} onClick={() => onAct("disable")}>
                {e.disable}
              </button>
            </>
          ) : (
            <button className="btn" disabled={busy} onClick={() => onAct("enable")}>
              {e.enable}
            </button>
          )}
        </div>
      </div>
      {item.enabled && item.url && (
        <div className="plg-sub">
          <label>{e.url}</label>
          <div className="plg-code">
            <code>{item.url}</code>
            <CopyButton text={item.url} />
          </div>
          <p className="field-hint">{e.urlHint}</p>
          {item.rotated_at && (
            <p className="plg-meta muted">
              {e.rotated}: {when.format(new Date(item.rotated_at))}
            </p>
          )}
        </div>
      )}
      {item.id && (
        <div className="plg-actions plg-sub">
          <button className="btn-text" aria-expanded={showIp} onClick={() => setShowIp(!showIp)}>
            {showIp ? e.ipHide : e.ipShow}
          </button>
          <button className="btn-text" aria-expanded={showCalls} onClick={() => setShowCalls(!showCalls)}>
            {showCalls ? e.hideCalls : e.showCalls}
          </button>
        </div>
      )}
      {showIp && item.id && <AppIpPolicyCard orbitId={orbit.id} appId={item.id} onOpenPolicies={onOpenPolicies} />}
      {showCalls && (
        <div className="plg-sub">
          <div className="plg-head">
            <h4>{e.calls}</h4>
            <button className="btn-text" onClick={() => void loadCalls()}>
              {refreshLabel}
            </button>
          </div>
          {error && (
            <p className="form-error" role="alert">
              {error}
            </p>
          )}
          {calls && calls.length === 0 && <p className="muted">{e.noCalls}</p>}
          {calls && calls.length > 0 && (
            <div className="plg-table-wrap">
              <table className="plg-table">
                <thead>
                  <tr>
                    <th scope="col">{e.when}</th>
                    <th scope="col">{e.method}</th>
                    <th scope="col">{e.status}</th>
                    <th scope="col">{e.duration}</th>
                    <th scope="col">{e.size}</th>
                    <th scope="col">{e.reason}</th>
                  </tr>
                </thead>
                <tbody>
                  {calls.map((c) => (
                    <tr key={c.id}>
                      <td>{when.format(new Date(c.created_at))}</td>
                      <td>{c.method}</td>
                      <td className={`plg-status-${statusClass(c.status)}`}>{c.status}</td>
                      <td>
                        {c.duration_ms} {e.ms}
                      </td>
                      <td>{humanBytes(c.size)}</td>
                      <td>{c.error ?? ""}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      )}
    </>
  );
}
