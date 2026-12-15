// «Ждать человека» in the console: the open forms of a run and of the flow, answered in place.
import { m } from "motion/react";
import { useEffect, useState, type FormEvent } from "react";
import { ApiError, api, type FlowGraph, type FlowWait, type NodeRun, type WaitField, type WaitRecord } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { collectValues, fieldError, FormField } from "../launch/FormFields";
import { useLaunchText } from "../launch/strings";
import { useFlowText } from "./strings";

/** What a card needs; a run's result gives the link, the console list gives the form. */
type WaitView = {
  id: string;
  run_id?: string;
  node_id: string;
  title: string;
  expires_at: string;
  link?: string;
  message?: string;
  fields?: WaitField[];
  notify_error?: string;
};

type Common = { orbitId: string; flowId: string; graph: FlowGraph; canRespond: boolean };

/** The time now, refreshed every minute, for "2 days left". */
function useNow(): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const id = window.setInterval(() => setNow(Date.now()), 60000);
    return () => window.clearInterval(id);
  }, []);
  return now;
}

const absolute = (link: string) => {
  try {
    return new URL(link, location.origin).href;
  } catch {
    return link;
  }
};

/** The open forms of one run, shown under its result while it waits. */
export function RunWaits(props: Common & { runId: string; status: string; nodes: NodeRun[]; waits?: FlowWait[]; onAnswered: (w: { id: string; node_id: string }) => void }) {
  const { orbitId, flowId, runId, status, nodes, waits, onAnswered } = props;
  const ft = useFlowText();
  const [records, setRecords] = useState<WaitRecord[] | null | undefined>(undefined);
  // Ask the console list again only when the run's waiting steps change.
  const sig = `${status}:${nodes
    .filter((n) => n.status === "waiting")
    .map((n) => n.node_id)
    .join(",")}`;
  useEffect(() => {
    if (status !== "waiting") return;
    let live = true;
    api.flowWaits(orbitId, flowId).then(
      (list) => live && setRecords(list.filter((w) => w.run_id === runId)),
      () => live && setRecords(null),
    );
    return () => {
      live = false;
    };
  }, [orbitId, flowId, runId, sig, status]);
  if (status !== "waiting") return null;
  const items: WaitView[] = records ? records.map((r) => ({ ...r, link: waits?.find((w) => w.id === r.id)?.link })) : (waits ?? []);
  if (items.length === 0) return null;
  return (
    <section className="run-waits" aria-label={ft.status.waiting}>
      {items.map((w) => (
        <WaitCard key={w.id} w={w} {...props} onAnswered={() => onAnswered(w)} />
      ))}
    </section>
  );
}

/** «Ждут ответа (N)»: open forms of this flow from other runs. */
export function OpenWaits(props: Common & { exclude: string; refresh: string }) {
  const { orbitId, flowId, exclude, refresh } = props;
  const ft = useFlowText();
  const [list, setList] = useState<WaitRecord[] | null>(null);
  const [sent, setSent] = useState<Set<string>>(new Set());
  useEffect(() => {
    let live = true;
    // A server without waits answers 404: then the section simply stays away.
    api.flowWaits(orbitId, flowId).then(
      (l) => {
        if (!live) return;
        setList(l);
        setSent(new Set());
      },
      () => live && setList(null),
    );
    return () => {
      live = false;
    };
  }, [orbitId, flowId, refresh]);
  const shown = (list ?? []).filter((w) => w.run_id !== exclude);
  const open = shown.filter((w) => !sent.has(w.id)).length;
  if (shown.length === 0) return null;
  return (
    <details className="open-waits">
      <summary>
        <span className="wait-dot" aria-hidden="true" />
        {ft.waitsTitle(open)}
      </summary>
      <p className="field-hint">{ft.waitsHint}</p>
      {shown.map((w) => (
        <WaitCard key={w.id} w={w} {...props} showRun onAnswered={() => setSent((s) => new Set(s).add(w.id))} />
      ))}
    </details>
  );
}

function WaitCard(props: Common & { w: WaitView; showRun?: boolean; onAnswered: () => void }) {
  const { w, graph, canRespond, showRun, onAnswered } = props;
  const ft = useFlowText();
  const lt = useLaunchText();
  const now = useNow();
  const [open, setOpen] = useState(false);
  const [state, setState] = useState<"open" | "sent" | "closed">("open");
  const [copied, setCopied] = useState(false);
  const left = new Date(w.expires_at).getTime() - now;
  const node = graph.nodes.find((n) => n.id === w.node_id);
  // The run's own copy of the form comes first; the step on the canvas fills the gaps.
  const fields = w.fields ?? (Array.isArray(node?.data.fields) ? (node!.data.fields as WaitField[]) : []);
  const submitLabel = typeof node?.data.submit_label === "string" ? node.data.submit_label : "";
  const link = w.link ? absolute(w.link) : "";
  return (
    <article className="wait-card" data-state={state}>
      <div className="wait-head">
        <span className="wait-dot" aria-hidden="true" />
        <span className="wait-title">{w.title || node?.title || w.node_id}</span>
        <span className="muted wait-left">{Number.isFinite(left) ? lt.timeLeft(left) : ""}</span>
      </div>
      {showRun && w.run_id && <span className="muted wait-run">{ft.waitRun(w.run_id)}</span>}
      {w.notify_error && (
        <p className="field-hint">
          {ft.waitNotifyError} {w.notify_error}
        </p>
      )}
      {state === "open" && link && (
        <div className="wait-link">
          <input className="mono" readOnly value={link} aria-label={ft.waitOpen} onFocus={(e) => e.currentTarget.select()} />
          <button
            type="button"
            className="btn-text"
            onClick={async () => {
              await navigator.clipboard?.writeText(link).catch(() => undefined);
              setCopied(true);
              window.setTimeout(() => setCopied(false), 1500);
            }}
          >
            {copied ? ft.waitCopied : ft.waitCopy}
          </button>
          <a className="btn-text" href={link} target="_blank" rel="noreferrer">
            {ft.waitOpen}
          </a>
        </div>
      )}
      {state === "open" && canRespond && (
        <button type="button" className="btn btn-quiet wait-toggle" aria-expanded={open} onClick={() => setOpen(!open)}>
          {open ? ft.waitHide : ft.waitRespond}
        </button>
      )}
      {state === "open" && open && (
        <WaitForm
          {...props}
          fields={fields}
          message={w.message}
          submitLabel={submitLabel}
          onDone={(s) => {
            setState(s);
            setOpen(false);
            if (s === "sent") onAnswered();
          }}
        />
      )}
      {state === "sent" && (
        <m.p className="wait-sent" role="status" initial={{ opacity: 0, y: 4 }} animate={{ opacity: 1, y: 0 }}>
          {ft.waitSent}
        </m.p>
      )}
      {state === "closed" && <p className="muted">{ft.waitClosed}</p>}
    </article>
  );
}

function WaitForm(props: Common & { w: WaitView; fields: WaitField[]; message?: string; submitLabel: string; onDone: (s: "sent" | "closed") => void }) {
  const { orbitId, flowId, w, fields, message, submitLabel, onDone } = props;
  const ft = useFlowText();
  const { t } = useI18n();
  const [values, setValues] = useState<Record<string, unknown>>({});
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  async function submit(e: FormEvent) {
    e.preventDefault();
    e.stopPropagation();
    if (busy) return;
    const r = collectValues(fields, values, { required: ft.waitRequired, badJson: ft.waitBadJson });
    setErrors(r.errors);
    setError(null);
    if (Object.keys(r.errors).length) return;
    setBusy(true);
    try {
      await api.respondWait(orbitId, flowId, w.id, r.values);
      onDone("sent");
    } catch (err) {
      const fe = fieldError(t, err);
      if (fe && fields.some((f) => f.name === fe.name)) setErrors({ [fe.name]: fe.text });
      else if (err instanceof ApiError && (err.status === 409 || err.code === "wait_closed")) onDone("closed");
      else setError(errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="wait-form" onSubmit={submit} noValidate>
      {message && <p className="wait-message">{message}</p>}
      {fields.length === 0 && <p className="muted">{ft.waitNoFields}</p>}
      {fields.map((f) => (
        <FormField
          key={f.name}
          f={f}
          value={values[f.name]}
          bad={false}
          error={errors[f.name]}
          onChange={(v) => {
            setValues((x) => ({ ...x, [f.name]: v }));
            if (errors[f.name]) setErrors((x) => Object.fromEntries(Object.entries(x).filter(([k]) => k !== f.name)));
          }}
        />
      ))}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <div className="run-actions">
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {submitLabel || ft.submitLabelDefault}
        </button>
      </div>
    </form>
  );
}
