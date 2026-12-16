import { useCallback, useEffect, useState } from "react";
import { useI18n } from "../i18n";
import { errorText } from "../errors";
import { securityApi, type AccessPoint, type AppIpState, type IpPolicy } from "./securityApi";
import { useSecurityText } from "./securityStrings";
import "./security.css";

/**
 * The IP restrictions of one app, for its access point page: for each access
 * point the app has (public page, Service API, MCP, and webhooks on flows) the
 * policies that guard it, the caller's own address, and a warning before a
 * change would shut the caller out. Admins and owners only: for anyone else
 * the server answers 403 and the card shows a note instead.
 *
 * Props: orbitId and appId (the assistant or flow ID); onOpenPolicies, if
 * given, is called by the "Create a policy" link so the host can open the
 * workspace settings on the IP policies page.
 */
export function AppIpPolicyCard(props: { orbitId: string; appId: string; onOpenPolicies?: () => void }) {
  const { orbitId, appId, onOpenPolicies } = props;
  const { t } = useI18n();
  const s = useSecurityText().card;
  const [state, setState] = useState<AppIpState | null>(null);
  const [policies, setPolicies] = useState<IpPolicy[]>([]);
  const [forbidden, setForbidden] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      const [st, list] = await Promise.all([securityApi.appIpState(orbitId, appId), securityApi.listIpPolicies(orbitId)]);
      setState(st);
      setPolicies(list.data);
      setError(null);
    } catch (e) {
      if (typeof e === "object" && e !== null && (e as { status?: number }).status === 403) setForbidden(true);
      else setError(errorText(t, e));
    }
  }, [orbitId, appId, t]);

  useEffect(() => {
    setState(null);
    setForbidden(false);
    void load();
  }, [load]);

  if (forbidden) {
    return (
      <section className="sec-section" aria-labelledby={`aip-${appId}`}>
        <h3 id={`aip-${appId}`}>{s.title}</h3>
        <p className="muted">{s.adminOnly}</p>
      </section>
    );
  }

  return (
    <section className="sec-section" aria-labelledby={`aip-${appId}`}>
      <h3 id={`aip-${appId}`}>{s.title}</h3>
      <p className="muted">{s.lead}</p>
      {state && (
        <p className="sec-myip">
          <span>{s.yourIp}:</span> <code>{state.my_ip}</code>
        </p>
      )}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {!state && !error && <p className="muted">{s.loading}</p>}
      {state && policies.length === 0 && (
        <p className="muted">
          {s.noPolicies}{" "}
          {onOpenPolicies && (
            <button className="btn-link" onClick={onOpenPolicies}>
              {s.createPolicies}
            </button>
          )}
        </p>
      )}
      {state &&
        state.points.map((pt) => (
          <PointEditor
            key={pt}
            point={pt}
            orbitId={orbitId}
            appId={appId}
            state={state}
            policies={policies}
            onSaved={(st) => setState(st)}
          />
        ))}
      {state && <p className="field-hint">{s.view}</p>}
    </section>
  );
}

function PointEditor(props: {
  point: AccessPoint;
  orbitId: string;
  appId: string;
  state: AppIpState;
  policies: IpPolicy[];
  onSaved: (s: AppIpState) => void;
}) {
  const { point, orbitId, appId, state, policies, onSaved } = props;
  const { t } = useI18n();
  const s = useSecurityText().card;
  const saved = state.policies[point] ?? [];
  const [selected, setSelected] = useState<string[]>(saved);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [ok, setOk] = useState(false);
  // Set when the chosen policies would not let the caller's own address in.
  const [lockout, setLockout] = useState<string | null>(null);

  // Follow the server when the saved list changes under us (another tab, a deleted policy).
  const savedKey = saved.join(",");
  useEffect(() => {
    setSelected(saved);
    setLockout(null);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [savedKey]);

  const dirty = [...selected].sort().join(",") !== [...saved].sort().join(",");
  const info = s.points[point];
  const toggle = (id: string) => {
    setOk(false);
    setLockout(null);
    setSelected((cur) => (cur.includes(id) ? cur.filter((x) => x !== id) : [...cur, id]));
  };

  async function save(force: boolean) {
    setBusy(true);
    setError(null);
    setOk(false);
    try {
      if (!force && selected.length > 0) {
        const check = await securityApi.checkAppIpPolicies(orbitId, appId, point, selected);
        if (!check.allowed) {
          setLockout(check.ip);
          setBusy(false);
          return;
        }
      }
      onSaved(await securityApi.setAppIpPolicies(orbitId, appId, point, selected));
      setLockout(null);
      setOk(true);
    } catch (e) {
      setError(errorText(t, e));
    } finally {
      setBusy(false);
    }
  }

  const passes = state.allows_me[point];
  return (
    <fieldset className="sec-point">
      <legend>{info.title}</legend>
      <p className="field-hint">{info.hint}</p>
      <p className={saved.length === 0 ? "muted" : "sec-status"}>
        {saved.length === 0 ? s.open : s.guarded(saved.length)}
        {saved.length > 0 && passes !== undefined && (
          <span className={passes ? "sec-pass" : "sec-block"}>
            {" · "}
            {passes ? s.mePasses : s.meBlocked}
          </span>
        )}
      </p>
      {policies.length > 0 && (
        <ul className="sec-pick">
          {policies.map((p) => (
            <li key={p.id}>
              <label>
                <input type="checkbox" checked={selected.includes(p.id)} onChange={() => toggle(p.id)} /> {p.name}
                <span className="muted"> · {p.entries.length}</span>
              </label>
            </li>
          ))}
        </ul>
      )}
      {lockout !== null && (
        <div className="sec-warn" role="alert">
          <p>{s.lockWarn.replace("{ip}", lockout)}</p>
          <div className="row-actions">
            <button className="btn btn-primary" type="button" disabled={busy} onClick={() => void save(true)}>
              {s.lockConfirm}
            </button>
            <button className="btn btn-quiet" type="button" onClick={() => setLockout(null)}>
              {s.lockCancel}
            </button>
          </div>
        </div>
      )}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {ok && (
        <p className="sec-ok" role="status">
          {s.saved}
        </p>
      )}
      {lockout === null && (
        <div className="row-actions">
          <button className="btn btn-primary" type="button" disabled={busy || !dirty} onClick={() => void save(false)}>
            {busy ? s.saving : s.save}
          </button>
          {saved.length > 0 && (
            <button
              className="btn btn-quiet"
              type="button"
              disabled={busy}
              onClick={() => {
                setSelected([]);
                setLockout(null);
              }}
            >
              {s.openAll}
            </button>
          )}
        </div>
      )}
    </fieldset>
  );
}
