import { m } from "motion/react";
import { useEffect, useState } from "react";
import type { Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { billingApi, type OrbitPlan, type Plan, type PlanUsage } from "./client";
import { useBillingText } from "./strings";
import "./billing.css";

type Row = { key: string; used: number; max: number; label: string };

/** The orbit's plan: what it includes and how much of each limit this month has used. */
export function PlanTab({ orbit }: { orbit: Orbit }) {
  const { t, lang } = useI18n();
  const bt = useBillingText();
  const [view, setView] = useState<OrbitPlan | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const isOwner = orbit.role === "owner";

  useEffect(() => {
    setView(null);
    billingApi.orbitPlan(orbit.id).then(setView, (e) => setError(errorText(t, e)));
  }, [orbit.id]); // eslint-disable-line react-hooks/exhaustive-deps

  // Pay or manage: Stripe's page opens in this window and brings the person back.
  const go = async (start: () => Promise<{ url: string }>) => {
    setBusy(true);
    setError(null);
    try {
      window.location.assign((await start()).url);
    } catch (e) {
      setError(errorText(t, e));
      setBusy(false);
    }
  };

  if (!view) {
    return error ? (
      <p className="form-error" role="alert">
        {error}
      </p>
    ) : (
      <p className="muted">{bt.loading}</p>
    );
  }

  const plan = view.plan;
  const reset = new Intl.DateTimeFormat(lang, { day: "numeric", month: "long", timeZone: "UTC" }).format(new Date(view.resets_at));
  const rows = plan ? limitRows(plan, view.usage, bt) : [];
  const reached = rows.some((r) => r.max > 0 && r.used >= r.max);
  const offers = (view.offers ?? []).filter((p) => p.id !== plan?.id);

  return (
    <div className="plan">
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <header className="plan-head">
        <h3>{plan ? bt.title(plan.name) : bt.noPlan}</h3>
        <p className="muted">
          {plan ? (plan.description ? `${plan.description} ` : "") + (view.own ? bt.ownPlan : bt.followsDefault) : bt.noPlanLead}
        </p>
      </header>

      {plan && (
        <>
          <ul className="plan-limits">
            {rows.map((r) => (
              <li key={r.key}>
                <div className="plan-limit-top">
                  <span className="plan-limit-name">{r.label}</span>
                  <span className="plan-limit-val">
                    {r.max > 0 ? bt.of(fmt(r.key, r.used, bt), fmt(r.key, r.max, bt)) : `${fmt(r.key, r.used, bt)}, ${bt.unlimited}`}
                  </span>
                </div>
                {r.max > 0 && <Meter used={r.used} max={r.max} label={r.label} />}
              </li>
            ))}
            <li>
              <div className="plan-limit-top">
                <span className="plan-limit-name">{bt.limits.public_pages}</span>
                <span className="plan-limit-val">
                  {plan.public_pages ? `${bt.included}, ${bt.inUse(view.usage.public_pages)}` : bt.notIncluded}
                </span>
              </div>
            </li>
            <li>
              <div className="plan-limit-top">
                <span className="plan-limit-name">{bt.limits.hide_branding}</span>
                <span className="plan-limit-val">{plan.hide_branding ? bt.included : bt.notIncluded}</span>
              </div>
            </li>
          </ul>
          <p className="muted plan-reset">{bt.resets(reset)}</p>
        </>
      )}

      {reached && <p className="access-note spend-alert">{view.stripe && isOwner ? bt.nearEnd : bt.nearEndNoPay}</p>}

      {view.stripe && (
        <section className="plan-buy" aria-labelledby="plan-buy-title">
          <h3 id="plan-buy-title">{bt.upgrade}</h3>
          {!isOwner ? (
            <p className="muted">{bt.ownerOnly}</p>
          ) : (
            <>
              <p className="muted">{bt.upgradeLead}</p>
              <ul className="plan-offers">
                {offers.map((p) => (
                  <li key={p.id}>
                    <div>
                      <strong>{p.name}</strong>
                      <span className="muted plan-offer-sum">{summary(p, bt)}</span>
                    </div>
                    <button className="btn btn-primary" disabled={busy} onClick={() => go(() => billingApi.checkout(orbit.id, p.id))}>
                      {busy ? bt.redirecting : bt.choose}
                    </button>
                  </li>
                ))}
              </ul>
              {view.can_manage && (
                <button className="btn btn-quiet" disabled={busy} onClick={() => go(() => billingApi.portal(orbit.id))}>
                  {bt.manage}
                </button>
              )}
            </>
          )}
        </section>
      )}
    </div>
  );
}

function Meter({ used, max, label }: { used: number; max: number; label: string }) {
  const share = Math.min(1, used / max);
  return (
    <div className="meter" role="meter" aria-label={label} aria-valuemin={0} aria-valuemax={max} aria-valuenow={Math.min(used, max)}>
      <m.div
        className={`meter-fill ${share >= 1 ? "is-full" : share >= 0.8 ? "is-near" : ""}`}
        initial={{ width: 0 }}
        animate={{ width: `${share * 100}%` }}
        transition={{ type: "spring", stiffness: 120, damping: 22 }}
      />
    </div>
  );
}

function limitRows(p: Plan, u: PlanUsage, bt: ReturnType<typeof useBillingText>): Row[] {
  const l = bt.limits;
  return [
    { key: "members", used: u.members + u.pending_invites, max: p.max_members, label: l.members },
    { key: "assistants", used: u.assistants, max: p.max_assistants, label: l.assistants },
    { key: "documents", used: u.documents, max: p.max_documents, label: l.documents },
    { key: "storage_mb", used: u.storage_mb, max: p.max_storage_mb, label: l.storage_mb },
    { key: "api_keys", used: u.api_keys, max: p.max_api_keys, label: l.api_keys },
    { key: "spend", used: u.spend, max: p.max_spend, label: l.spend },
    { key: "runs", used: u.runs, max: p.max_runs, label: l.runs },
  ];
}

function fmt(key: string, n: number, bt: ReturnType<typeof useBillingText>): string {
  if (key === "storage_mb") return bt.mb(n);
  if (key === "spend") return bt.money(n);
  return String(Math.round(n));
}

function summary(p: Plan, bt: ReturnType<typeof useBillingText>): string {
  const parts: string[] = [];
  const add = (key: string, max: number) => max > 0 && parts.push(`${bt.limits[key].toLowerCase()}: ${fmt(key, max, bt)}`);
  add("members", p.max_members);
  add("assistants", p.max_assistants);
  add("storage_mb", p.max_storage_mb);
  add("spend", p.max_spend);
  add("runs", p.max_runs);
  return parts.join(" · ");
}
