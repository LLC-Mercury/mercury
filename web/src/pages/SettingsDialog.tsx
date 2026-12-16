import { m } from "motion/react";
import { lazy, Suspense, useEffect, useRef, type KeyboardEvent } from "react";
import type { Account, Area, Assistant, Flow, Invite, Library, Member, Orbit } from "../api";
import { PlanTab } from "../billing/PlanTab";
import { setQuery, type SettingsTab } from "../router";
import { Icon, type IconName } from "../shell/icons";
import { useShellText } from "../shell/shellStrings";
import { Audit } from "./Audit";
import { Members } from "./Members";
import { Notifications } from "./Notifications";
import { OrbitSettings } from "./OrbitSettings";
import type { OrbitPermissions } from "./permissions";
import { Spend } from "./Spend";
import { IpPolicies } from "../security/IpPolicies";
import { Branding } from "../branding/Branding";
import { ArchivedLogs } from "../archive/ArchivedLogs";
import "./console.css";

const Insights = lazy(() => import("../launch/Insights").then((x) => ({ default: x.Insights })));

type Def = { id: SettingsTab; label: string; icon: IconName; area: Area; adminOnly?: boolean };

/**
 * The workspace settings: one dialog with a tab for each thing that used to be a
 * page of the sidebar. The open tab lives in the address (?settings=members), so a
 * link can open it. Who sees which tab is decided exactly as before: a custom role
 * may take an area away, and some tabs are for owners and admins only.
 */
export function SettingsDialog(props: {
  orbit: Orbit;
  account: Account;
  perms: OrbitPermissions;
  /** The tab asked for in the address; a tab the person may not see gives way to the first one they may. */
  tab: string;
  members: Member[];
  invites: Invite[];
  assistants: Assistant[];
  flows: Flow[];
  libraries: Library[];
  onMembersChanged: () => void;
  onRenamed: () => void;
  onLeft: () => void;
}) {
  const { orbit, account, perms, tab, members, invites, assistants, flows, libraries, onMembersChanged, onRenamed, onLeft } = props;
  const st = useShellText();
  const canSeeInvites = orbit.role === "owner" || orbit.role === "admin";
  const panel = (area: Area): Orbit => perms.orbitFor(orbit, area);

  const defs: Def[] = [
    { id: "members", label: st.setMembers, icon: "members", area: "members" },
    { id: "plan", label: st.setPlan, icon: "plan", area: "settings" },
    { id: "spend", label: st.setSpend, icon: "spend", area: "spend" },
    { id: "analytics", label: st.setAnalytics, icon: "insights", area: "launch" },
    { id: "notify", label: st.setNotify, icon: "notify", area: "settings", adminOnly: true },
    { id: "ip", label: st.setIp, icon: "key", area: "settings", adminOnly: true },
    { id: "branding", label: st.setBranding, icon: "site", area: "settings", adminOnly: true },
    { id: "archive", label: st.setArchive, icon: "history", area: "settings", adminOnly: true },
    { id: "audit", label: st.setAudit, icon: "audit", area: "settings", adminOnly: true },
    { id: "general", label: st.setGeneral, icon: "settings", area: "settings", adminOnly: true },
  ];
  const visible = defs.filter((d) => (!d.adminOnly || canSeeInvites) && perms.can(d.area));
  const current = visible.find((d) => d.id === tab) ?? visible[0];

  const close = () => setQuery({ settings: null }, { replace: true });
  const pick = (id: SettingsTab) => setQuery({ settings: id }, { replace: true });

  const sheet = useRef<HTMLDivElement>(null);
  const opener = useRef<Element | null>(document.activeElement);
  useEffect(() => {
    sheet.current?.querySelector<HTMLElement>('[role="tab"][aria-selected="true"]')?.focus();
    const back = opener.current as HTMLElement | null;
    const overflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    return () => {
      document.body.style.overflow = overflow;
      back?.focus?.();
    };
  }, []);

  // Escape closes; Tab stays inside the dialog.
  const onKey = (e: KeyboardEvent) => {
    if (e.key === "Escape") {
      e.stopPropagation();
      close();
    } else if (e.key === "Tab" && sheet.current) {
      const f = [...sheet.current.querySelectorAll<HTMLElement>('a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), summary, [tabindex="0"]')].filter((x) => x.offsetParent !== null);
      if (f.length === 0) return;
      const first = f[0];
      const last = f[f.length - 1];
      if (e.shiftKey && document.activeElement === first) (e.preventDefault(), last.focus());
      else if (!e.shiftKey && document.activeElement === last) (e.preventDefault(), first.focus());
    }
  };

  const onTabKey = (e: KeyboardEvent<HTMLElement>) => {
    const i = visible.findIndex((d) => d.id === current?.id);
    const next = e.key === "ArrowDown" || e.key === "ArrowRight" ? i + 1 : e.key === "ArrowUp" || e.key === "ArrowLeft" ? i - 1 : e.key === "Home" ? 0 : e.key === "End" ? visible.length - 1 : null;
    if (next === null || visible.length === 0) return;
    e.preventDefault();
    const d = visible[(next + visible.length) % visible.length];
    pick(d.id);
    window.setTimeout(() => sheet.current?.querySelector<HTMLElement>(`#set-tab-${d.id}`)?.focus(), 0);
  };

  return (
    <m.div className="set-scrim" initial={{ opacity: 0 }} animate={{ opacity: 1 }} transition={{ duration: 0.15 }} onMouseDown={(e) => e.target === e.currentTarget && close()} onKeyDown={onKey}>
      <m.div
        ref={sheet}
        className="set-sheet"
        role="dialog"
        aria-modal="true"
        aria-labelledby="set-title"
        initial={{ opacity: 0, y: 14 }}
        animate={{ opacity: 1, y: 0 }}
        transition={{ duration: 0.2, ease: "easeOut" }}
      >
        <header className="set-head">
          <h2 id="set-title">{st.settingsTitle}</h2>
          <span className="muted set-orbit">{orbit.name}</span>
          <button type="button" className="btn-icon set-close" onClick={close} aria-label={st.settingsClose} title={st.settingsClose}>
            <Icon name="close" />
          </button>
        </header>
        <div className="set-main">
          <div className="set-tabs" role="tablist" aria-label={st.settingsTabs} aria-orientation="vertical" onKeyDown={onTabKey}>
            {visible.map((d) => (
              <button
                key={d.id}
                id={`set-tab-${d.id}`}
                type="button"
                role="tab"
                className="set-tab"
                aria-selected={d.id === current?.id}
                aria-controls="set-panel"
                tabIndex={d.id === current?.id ? 0 : -1}
                onClick={() => pick(d.id)}
              >
                <span className="side-ico">
                  <Icon name={d.icon} />
                </span>
                <span>{d.label}</span>
              </button>
            ))}
          </div>
          <div className="set-panel" id="set-panel" role="tabpanel" aria-labelledby={current ? `set-tab-${current.id}` : undefined} tabIndex={-1}>
            {current?.id === "members" && (
              <Members
                orbit={panel("members")}
                account={account}
                members={members}
                invites={invites}
                items={{ assistants, flows, libraries }}
                canEditRoles={panel("members").role === "owner" || panel("members").role === "admin"}
                onChanged={onMembersChanged}
                onLeft={onLeft}
              />
            )}
            {current?.id === "plan" && <PlanTab orbit={panel("settings")} />}
            {current?.id === "spend" && <Spend orbit={panel("spend")} />}
            {current?.id === "analytics" && (
              <Suspense fallback={null}>
                <Insights
                  orbit={panel("launch")}
                  apps={[
                    ...assistants.map((a) => ({ id: a.id, name: a.name, kind: "assistant" as const })),
                    ...flows.map((f) => ({ id: f.id, name: f.name, kind: f.kind === "chat" ? ("chat_flow" as const) : ("flow" as const) })),
                  ]}
                />
              </Suspense>
            )}
            {current?.id === "notify" && <Notifications orbit={panel("settings")} />}
            {current?.id === "ip" && <IpPolicies orbit={panel("settings")} />}
            {current?.id === "branding" && <Branding orbit={panel("settings")} />}
            {current?.id === "archive" && <ArchivedLogs orbit={panel("settings")} />}
            {current?.id === "audit" && <Audit orbit={panel("settings")} />}
            {current?.id === "general" && <OrbitSettings orbit={panel("settings")} onRenamed={onRenamed} onDeleted={onLeft} />}
            {!current && <p className="muted">—</p>}
          </div>
        </div>
      </m.div>
    </m.div>
  );
}

export type { SettingsTab };
