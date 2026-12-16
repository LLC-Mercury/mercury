import { useEffect, useState, type FormEvent } from "react";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { billingApi, type OperatorOrbit, type Plan, type PlanInput } from "./client";
import { PythonSection } from "../python/PythonSection";
import { useBillingText } from "./strings";
import "./billing.css";

const blank: PlanInput = {
  name: "",
  description: "",
  max_members: 0,
  max_assistants: 0,
  max_storage_mb: 0,
  max_documents: 0,
  max_spend: 0,
  max_runs: 0,
  max_api_keys: 0,
  public_pages: true,
  hide_branding: true,
  stripe_price_id: "",
  is_default: false,
};

/** The instance operator's area: plans and every orbit's plan and usage. */
export function Operator({ onClose }: { onClose: () => void }) {
  const { t } = useI18n();
  const bt = useBillingText();
  const [plans, setPlans] = useState<Plan[] | null>(null);
  const [editing, setEditing] = useState<{ id: string | null; draft: PlanInput } | null>(null);
  const [error, setError] = useState<string | null>(null);

  const loadPlans = () => billingApi.plans().then((r) => setPlans(r.data), (e) => setError(errorText(t, e)));
  useEffect(() => void loadPlans(), []); // eslint-disable-line react-hooks/exhaustive-deps

  return (
    <main className="operator">
      <button className="btn-text operator-back" onClick={onClose}>
        ← {bt.back}
      </button>
      <h1>{bt.opTitle}</h1>
      <p className="lead">{bt.opLead}</p>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}

      <section className="operator-block" aria-labelledby="op-plans">
        <div className="operator-bar">
          <h2 id="op-plans">{bt.plans}</h2>
          {!editing && (
            <button className="btn btn-quiet" onClick={() => setEditing({ id: null, draft: blank })}>
              {bt.newPlan}
            </button>
          )}
        </div>
        <p className="muted">{bt.defaultHint}</p>
        {editing && (
          <PlanForm
            key={editing.id ?? "new"}
            id={editing.id}
            draft={editing.draft}
            onDone={() => {
              setEditing(null);
              loadPlans();
            }}
            onCancel={() => setEditing(null)}
          />
        )}
        {plans && plans.length === 0 && !editing && <p className="access-note">{bt.noPlans}</p>}
        <ul className="operator-plans">
          {plans?.map((p) => (
            <li key={p.id}>
              <div>
                <strong>{p.name}</strong>
                {p.is_default && <span className="badge">{bt.defaultBadge}</span>}
                <p className="muted">
                  {p.description && `${p.description} · `}
                  {bt.orbitsCount(p.orbits ?? 0)}
                </p>
              </div>
              <button
                className="btn-text"
                onClick={() => {
                  const { id: _id, orbits: _o, ...draft } = p;
                  setEditing({ id: p.id, draft });
                }}
              >
                {bt.edit}
              </button>
            </li>
          ))}
        </ul>
      </section>

      <OrbitTable plans={plans ?? []} onChanged={loadPlans} onError={setError} />

      <PythonSection />
    </main>
  );
}

function PlanForm(props: { id: string | null; draft: PlanInput; onDone: () => void; onCancel: () => void }) {
  const { t } = useI18n();
  const bt = useBillingText();
  const [d, setD] = useState<PlanInput>(props.draft);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const num = (k: keyof PlanInput) => (e: { target: { value: string } }) =>
    setD({ ...d, [k]: Number(e.target.value.replace(",", ".")) || 0 });

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      if (props.id) await billingApi.updatePlan(props.id, d);
      else await billingApi.createPlan(d);
      props.onDone();
    } catch (err) {
      setError(errorText(t, err));
      setBusy(false);
    }
  }

  async function remove() {
    if (!props.id || !window.confirm(bt.confirmDelete(d.name))) return;
    setBusy(true);
    try {
      await billingApi.deletePlan(props.id);
      props.onDone();
    } catch (err) {
      setError(errorText(t, err));
      setBusy(false);
    }
  }

  const number = (k: keyof PlanInput, label: string, inputMode: "numeric" | "decimal" = "numeric") => (
    <label className="field">
      <span className="field-label">{label}</span>
      <input inputMode={inputMode} value={String(d[k])} onChange={num(k)} />
    </label>
  );

  return (
    <form className="plan-form" onSubmit={submit}>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <label className="field">
        <span className="field-label">{bt.fName}</span>
        <input value={d.name} maxLength={60} required onChange={(e) => setD({ ...d, name: e.target.value })} />
      </label>
      <label className="field">
        <span className="field-label">{bt.fDesc}</span>
        <input value={d.description} maxLength={500} onChange={(e) => setD({ ...d, description: e.target.value })} />
      </label>
      <p className="muted">{bt.fZeroHint}</p>
      <div className="plan-grid">
        {number("max_members", bt.fMembers)}
        {number("max_assistants", bt.fAssistants)}
        {number("max_storage_mb", bt.fStorage)}
        {number("max_documents", bt.fDocuments)}
        {number("max_spend", bt.fSpend, "decimal")}
        {number("max_runs", bt.fRuns)}
        {number("max_api_keys", bt.fKeys)}
      </div>
      <label className="check">
        <input type="checkbox" checked={d.public_pages} onChange={(e) => setD({ ...d, public_pages: e.target.checked })} />
        <span>{bt.fPublic}</span>
      </label>
      <label className="check">
        <input type="checkbox" checked={d.hide_branding} onChange={(e) => setD({ ...d, hide_branding: e.target.checked })} />
        <span>{bt.fHideBranding}</span>
      </label>
      <label className="check">
        <input type="checkbox" checked={d.is_default} onChange={(e) => setD({ ...d, is_default: e.target.checked })} />
        <span>{bt.fDefault}</span>
      </label>
      <label className="field">
        <span className="field-label">{bt.fPrice}</span>
        <input value={d.stripe_price_id} placeholder="price_…" onChange={(e) => setD({ ...d, stripe_price_id: e.target.value })} />
        <span className="field-hint">{bt.fPriceHint}</span>
      </label>
      <div className="plan-form-actions">
        <button className="btn btn-primary" disabled={busy || !d.name.trim()}>
          {props.id ? bt.save : bt.create}
        </button>
        <button type="button" className="btn btn-quiet" onClick={props.onCancel}>
          {bt.cancel}
        </button>
        {props.id && (
          <button type="button" className="btn-text plan-delete" disabled={busy} onClick={remove}>
            {bt.del}
          </button>
        )}
      </div>
    </form>
  );
}

function OrbitTable(props: { plans: Plan[]; onChanged: () => void; onError: (s: string | null) => void }) {
  const { t } = useI18n();
  const bt = useBillingText();
  const [q, setQ] = useState("");
  const [rows, setRows] = useState<OperatorOrbit[]>([]);
  const [total, setTotal] = useState(0);

  const load = (query: string, offset: number) =>
    billingApi.orbits(query, offset).then(
      (r) => {
        setRows((old) => (offset === 0 ? r.data : [...old, ...r.data]));
        setTotal(r.total);
      },
      (e) => props.onError(errorText(t, e)),
    );
  useEffect(() => {
    const h = setTimeout(() => void load(q, 0), 250);
    return () => clearTimeout(h);
  }, [q]); // eslint-disable-line react-hooks/exhaustive-deps

  async function move(o: OperatorOrbit, planId: string) {
    props.onError(null);
    try {
      await billingApi.setOrbitPlan(o.id, planId);
      await load(q, 0);
      props.onChanged();
    } catch (e) {
      props.onError(errorText(t, e));
    }
  }

  const defaultName = props.plans.find((p) => p.is_default)?.name;

  return (
    <section className="operator-block" aria-labelledby="op-orbits">
      <h2 id="op-orbits">{bt.orbits}</h2>
      <label className="field">
        <span className="sr-only">{bt.search}</span>
        <input type="search" value={q} placeholder={bt.search} onChange={(e) => setQ(e.target.value)} />
      </label>
      {rows.length === 0 ? (
        <p className="muted">{bt.noOrbits}</p>
      ) : (
        <ul className="operator-orbits">
          {rows.map((o) => (
            <li key={o.id}>
              <div className="operator-orbit-name">
                <strong>{o.name}</strong>
                <span className="muted">{o.owner}</span>
                {o.stripe && <span className="badge">{bt.paid}</span>}
              </div>
              <p className="muted operator-orbit-use">{bt.usage(o.members, o.assistants, Math.round(o.storage_mb), bt.money(o.spend), o.runs)}</p>
              <label className="field operator-orbit-plan">
                <span className="sr-only">{bt.colPlan}</span>
                <select value={o.own_plan ? o.plan_id : ""} onChange={(e) => move(o, e.target.value)}>
                  <option value="">{defaultName ? `${bt.byDefault}: ${defaultName}` : bt.noPlan}</option>
                  {props.plans.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.name}
                    </option>
                  ))}
                </select>
              </label>
            </li>
          ))}
        </ul>
      )}
      {rows.length < total && (
        <button className="btn btn-quiet" onClick={() => load(q, rows.length)}>
          {bt.more}
        </button>
      )}
    </section>
  );
}
