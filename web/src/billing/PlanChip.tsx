import { useEffect, useState } from "react";
import type { Orbit } from "../api";
import { setQuery } from "../router";
import { useShellText } from "../shell/shellStrings";
import { billingApi, type OrbitPlan, type Plan, type PlanUsage } from "./client";

/** The share of the tightest limit that is used, 0 to 1; null when the plan limits nothing. */
export function usageShare(p: Plan, u: PlanUsage): number | null {
  const pairs: [number, number][] = [
    [u.members + u.pending_invites, p.max_members],
    [u.assistants, p.max_assistants],
    [u.documents, p.max_documents],
    [u.storage_mb, p.max_storage_mb],
    [u.api_keys, p.max_api_keys],
    [u.spend, p.max_spend],
    [u.runs, p.max_runs],
  ];
  const shares = pairs.filter(([, max]) => max > 0).map(([used, max]) => Math.min(1, used / max));
  return shares.length ? Math.max(...shares) : null;
}

/**
 * A small ring beside the orbit switcher: how much of the plan this month has
 * used. A click opens the plan tab of the workspace settings. It stays out of
 * the way when the plan cannot be read.
 */
export function PlanChip({ orbit }: { orbit: Orbit }) {
  const st = useShellText();
  const [view, setView] = useState<OrbitPlan | null>(null);
  useEffect(() => {
    let live = true;
    billingApi.orbitPlan(orbit.id).then(
      (v) => live && setView(v),
      () => live && setView(null),
    );
    return () => {
      live = false;
    };
  }, [orbit.id]);
  if (!view) return null;
  const share = view.plan ? usageShare(view.plan, view.usage) : null;
  const pct = share === null ? null : Math.round(share * 100);
  const name = view.plan?.name ?? st.planChipNone;
  const label = st.planChip(name, pct);
  // The number in the ring says what it is: the percent of the tightest limit, or the infinity sign when nothing is limited.
  const mark = pct === null ? "∞" : String(pct);
  const r = 12;
  const c = 2 * Math.PI * r;
  return (
    <button type="button" className="plan-chip" title={label} aria-label={label} onClick={() => setQuery({ settings: "plan" })}>
      <svg width="32" height="32" viewBox="0 0 32 32" aria-hidden="true">
        <circle cx="16" cy="16" r={r} fill="none" stroke="var(--line)" strokeWidth="3" />
        {share !== null && (
          <circle
            cx="16"
            cy="16"
            r={r}
            fill="none"
            stroke={share >= 0.9 ? "var(--danger)" : "var(--accent)"}
            strokeWidth="3"
            strokeLinecap="round"
            strokeDasharray={`${share * c} ${c}`}
            transform="rotate(-90 16 16)"
          />
        )}
        <text x="16" y="16" textAnchor="middle" dominantBaseline="central" className="plan-chip-mark" data-small={mark.length > 2 || undefined}>
          {mark}
        </text>
      </svg>
      <span className="plan-chip-name">{name}</span>
    </button>
  );
}
