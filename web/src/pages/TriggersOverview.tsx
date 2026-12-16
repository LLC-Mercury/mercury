import { useEffect, useMemo, useState } from "react";
import type { Flow, Orbit } from "../api";
import { useI18n } from "../i18n";
import { describeCron, useTriggerText } from "../flow/triggerStrings";
import { triggerApi, type Trigger } from "../flow/Triggers";
import { Link, appPath } from "../router";
import { useShellText } from "../shell/shellStrings";
import "./console.css";

type Entry = { flow: Flow; trigger: Trigger };

/**
 * Every trigger of every flow in the orbit, read only, with a link to the flow
 * where it can be changed. There is no orbit-wide call for triggers, so the
 * flows' own lists are fetched side by side.
 */
export function TriggersOverview({ orbit, flows }: { orbit: Orbit; flows: Flow[] }) {
  const { lang } = useI18n();
  const st = useShellText();
  const tt = useTriggerText();
  const [entries, setEntries] = useState<Entry[] | null>(null);
  const [failed, setFailed] = useState(false);
  // Chat flows are not started by triggers.
  const candidates = useMemo(() => flows.filter((f) => f.kind === "flow"), [flows]);
  const key = candidates.map((f) => f.id).join(",");

  useEffect(() => {
    let live = true;
    setFailed(false);
    Promise.allSettled(candidates.map((f) => triggerApi.list(orbit.id, f.id).then((list) => list.map((trigger) => ({ flow: f, trigger }) as Entry)))).then((res) => {
      if (!live) return;
      setFailed(res.some((r) => r.status === "rejected"));
      setEntries(res.flatMap((r) => (r.status === "fulfilled" ? r.value : [])));
    });
    return () => {
      live = false;
    };
    // The flows' ids decide what to fetch, not the array's identity.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id, key]);

  const when = new Intl.DateTimeFormat(lang, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
  const at = (iso?: string) => (iso ? when.format(new Date(iso)) : "—");

  return (
    <section aria-labelledby="triggers-title">
      <h2 id="triggers-title" className="int-title">
        {st.triggersTitle}
      </h2>
      <p className="lead section-lead">{st.triggersLead}</p>
      {failed && <p className="access-note">{st.triggersLoadFailed}</p>}
      {entries && entries.length === 0 && <p className="muted empty-line">{st.triggersEmpty}</p>}
      {entries && entries.length > 0 && (
        <div className="trig-table-wrap">
          <table className="trig-table">
            <thead>
              <tr>
                <th scope="col">{st.triggersFlow}</th>
                <th scope="col">{st.triggersKind}</th>
                <th scope="col">{st.triggersState}</th>
                <th scope="col">{st.triggersNext}</th>
                <th scope="col">{st.triggersLast}</th>
              </tr>
            </thead>
            <tbody>
              {entries.map(({ flow, trigger: tr }) => {
                const words = tr.kind === "schedule" ? describeCron(tt, tr.cron ?? "") : null;
                return (
                  <tr key={tr.id}>
                    <th scope="row">
                      <Link className="trig-flow" to={appPath(orbit.id, flow.id, "access")} title={st.triggersOpen}>
                        {flow.name}
                      </Link>
                    </th>
                    <td>
                      <span className="trig-kind">{tt.kindShort[tr.kind] ?? tr.kind}</span>
                      <span className="muted trig-detail">{tr.name !== (words ?? "") && tr.name ? tr.name : (words ?? tr.cron)}</span>
                    </td>
                    <td>
                      <span className={`trig-state${tr.enabled ? " is-on" : ""}`}>{tr.enabled ? st.triggersOn : st.triggersOff}</span>
                    </td>
                    <td>{tr.enabled ? at(tr.next_run_at) : "—"}</td>
                    <td>
                      {at(tr.last_run_at)}
                      {tr.last_status && <span className="muted trig-detail">{tt.status[tr.last_status] ?? tr.last_status}</span>}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      {entries === null && !failed && <p className="muted">…</p>}
    </section>
  );
}
