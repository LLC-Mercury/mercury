import { AnimatePresence, m } from "motion/react";
import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { ApiError, request, type Flow, type FlowGraph } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { CopyField } from "../pages/Access";
import { describeCron, useTriggerText, type TriggerText } from "./triggerStrings";

// ---- API ----

export type Trigger = {
  id: string;
  flow_id: string;
  kind: "schedule" | "webhook";
  name: string;
  enabled: boolean;
  cron?: string;
  timezone?: string;
  inputs: Record<string, unknown>;
  token_prefix?: string;
  signed: boolean;
  next_run_at?: string;
  last_run_at?: string;
  last_run_id?: string;
  last_status?: string;
  last_error?: string;
  created_at: string;
  updated_at: string;
};

/** Webhook is a hook's address and secret: the server shows them only once. */
export type Webhook = { url: string; token: string; secret?: string; header?: string };
type Issued = { trigger: Trigger; webhook?: Webhook };

export type TriggerInput = {
  kind?: "schedule" | "webhook";
  name?: string;
  enabled?: boolean;
  cron?: string;
  timezone?: string;
  inputs?: Record<string, unknown>;
  signed?: boolean;
};

const triggersPath = (orbitId: string, flowId: string) => `/api/v1/orbits/${orbitId}/flows/${flowId}/triggers`;

export const triggerApi = {
  list: (orbitId: string, flowId: string) => request<{ data: Trigger[] }>("GET", triggersPath(orbitId, flowId)).then((r) => r.data),
  create: (orbitId: string, flowId: string, body: TriggerInput) => request<Issued>("POST", triggersPath(orbitId, flowId), body),
  update: (orbitId: string, flowId: string, id: string, body: TriggerInput) =>
    request<Trigger>("PATCH", `${triggersPath(orbitId, flowId)}/${id}`, body),
  remove: (orbitId: string, flowId: string, id: string) => request<void>("DELETE", `${triggersPath(orbitId, flowId)}/${id}`),
  rotate: (orbitId: string, flowId: string, id: string) => request<Issued>("POST", `${triggersPath(orbitId, flowId)}/${id}/rotate`),
};

// ---- helpers ----

type StartField = { name: string; label?: string; type: string; required?: boolean; options?: string[] };

function startFields(graph: FlowGraph): StartField[] {
  const start = graph.nodes.find((n) => n.type === "start" && !n.parent);
  const inputs = start?.data.inputs;
  return Array.isArray(inputs) ? (inputs as StartField[]).filter((f) => f && typeof f.name === "string") : [];
}

function browserZone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  } catch {
    return "UTC";
  }
}

function allZones(): string[] {
  const intl = Intl as unknown as { supportedValuesOf?: (key: string) => string[] };
  try {
    return intl.supportedValuesOf?.("timeZone") ?? [];
  } catch {
    return [];
  }
}

function triggerError(tt: TriggerText, fallback: (e: unknown) => string, fields: StartField[], e: unknown): string {
  if (e instanceof ApiError) {
    if (e.code === "validation" && e.field) {
      const input = e.field.startsWith("inputs.") ? e.field.slice("inputs.".length) : null;
      const name = input !== null ? (fields.find((f) => f.name === input)?.label || input) : (tt.fields[e.field] ?? e.field);
      return tt.fieldError(name, tt.reasons[e.reason ?? ""] ?? e.message);
    }
    if (tt.errors[e.code]) return tt.errors[e.code];
  }
  return fallback(e);
}

function curlExample(w: Webhook, fields: StartField[]): string {
  const sample = Object.fromEntries(fields.map((f) => [f.name, f.type === "number" ? 1 : f.type === "checkbox" ? true : "…"]));
  const body = JSON.stringify(sample).replace(/'/g, "'\\''");
  if (!w.secret) {
    return [`curl -X POST ${w.url} \\`, `  -H "Content-Type: application/json" \\`, `  -d '${body}'`].join("\n");
  }
  return [
    `BODY='${body}'`,
    `TS=$(date +%s)`,
    `SIG=$(printf '%s.%s' "$TS" "$BODY" | openssl dgst -sha256 -hmac '${w.secret}' | sed 's/^.* //')`,
    `curl -X POST ${w.url} \\`,
    `  -H "Content-Type: application/json" \\`,
    `  -H "X-Mercury-Timestamp: $TS" \\`,
    `  -H "${w.header ?? "X-Mercury-Signature"}: sha256=$SIG" \\`,
    `  --data-binary "$BODY"`,
  ].join("\n");
}

// ---- popover ----

/** Triggers lists a flow's schedules and webhooks and adds new ones. */
export function Triggers({ orbitId, flow, graph, canEdit }: { orbitId: string; flow: Flow; graph: FlowGraph; canEdit: boolean }) {
  const tt = useTriggerText();
  const { t, lang } = useI18n();
  const fields = useMemo(() => startFields(graph), [graph]);
  const [list, setList] = useState<Trigger[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [adding, setAdding] = useState(false);
  const [issued, setIssued] = useState<Webhook | null>(null);
  const chat = flow.kind === "chat";
  const fail = useCallback((e: unknown) => setError(triggerError(tt, (x) => errorText(t, x), fields, e)), [tt, t, fields]);
  const failRef = useRef(fail);
  failRef.current = fail;

  const load = useCallback(() => {
    triggerApi.list(orbitId, flow.id).then(setList, (e) => failRef.current(e));
  }, [orbitId, flow.id]);

  useEffect(() => {
    if (chat) return;
    load();
    // Statuses change while the popover is open: look again now and then.
    const timer = window.setInterval(load, 15000);
    return () => window.clearInterval(timer);
  }, [chat, load]);

  const replace = (tr: Trigger) => setList((cur) => (cur ?? []).map((x) => (x.id === tr.id ? tr : x)));

  const toggle = async (tr: Trigger) => {
    setError(null);
    replace({ ...tr, enabled: !tr.enabled });
    try {
      replace(await triggerApi.update(orbitId, flow.id, tr.id, { enabled: !tr.enabled }));
    } catch (e) {
      replace(tr);
      fail(e);
    }
  };

  const remove = async (tr: Trigger) => {
    if (!window.confirm(tt.removeConfirm)) return;
    setError(null);
    try {
      await triggerApi.remove(orbitId, flow.id, tr.id);
      setList((cur) => (cur ?? []).filter((x) => x.id !== tr.id));
    } catch (e) {
      fail(e);
    }
  };

  const rotate = async (tr: Trigger) => {
    if (!window.confirm(tt.rotateConfirm)) return;
    setError(null);
    try {
      const res = await triggerApi.rotate(orbitId, flow.id, tr.id);
      replace(res.trigger);
      if (res.webhook) setIssued(res.webhook);
    } catch (e) {
      fail(e);
    }
  };

  const when = new Intl.DateTimeFormat(lang, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });

  return (
    <m.div
      className="flow-pop flow-api flow-triggers"
      initial={{ opacity: 0, y: -6 }}
      animate={{ opacity: 1, y: 0 }}
      exit={{ opacity: 0, y: -6 }}
      transition={{ duration: 0.15 }}
    >
      <section className="access-block">
        <h3>{tt.title}</h3>
        <p className="muted">{tt.hint}</p>
        {chat ? (
          <p className="access-note">{tt.chatFlow}</p>
        ) : (
          <>
            {!flow.live && <p className="access-note">{tt.needsPublish}</p>}

            <AnimatePresence initial={false}>
              {issued && (
                <m.div className="key-reveal trigger-reveal" initial={{ opacity: 0, height: 0 }} animate={{ opacity: 1, height: "auto" }} exit={{ opacity: 0, height: 0 }}>
                  <strong>{tt.revealTitle}</strong>
                  <p className="key-reveal-note">{tt.revealNote}</p>
                  <span className="field-label">{tt.url}</span>
                  <CopyField value={issued.url} label={tt.url} />
                  {issued.secret && (
                    <>
                      <span className="field-label">{tt.secret}</span>
                      <CopyField value={issued.secret} label={tt.secret} />
                    </>
                  )}
                  <span className="field-label">{tt.example}</span>
                  <Example text={curlExample(issued, fields)} />
                  <span className="field-hint">{tt.exampleHint}</span>
                  <button className="btn btn-quiet trigger-done" onClick={() => setIssued(null)}>
                    {tt.done}
                  </button>
                </m.div>
              )}
            </AnimatePresence>

            {list && list.length === 0 && !adding && <p className="muted">{tt.empty}</p>}
            {list && list.length > 0 && (
              <ul className="trigger-list">
                {list.map((tr) => (
                  <li key={tr.id} className={`trigger-item${tr.enabled ? "" : " is-off"}`}>
                    <div className="trigger-head">
                      <span className={`trigger-kind trigger-kind-${tr.kind}`}>{tt.kindShort[tr.kind] ?? tr.kind}</span>
                      <strong className="trigger-name" id={`trigger-${tr.id}`}>
                        {tr.name}
                      </strong>
                      <button
                        type="button"
                        role="switch"
                        aria-checked={tr.enabled}
                        aria-labelledby={`trigger-${tr.id}`}
                        title={tt.enabled}
                        className="switch trigger-switch"
                        disabled={!canEdit}
                        onClick={() => toggle(tr)}
                      >
                        <m.span className="switch-knob" layout transition={{ type: "spring", stiffness: 600, damping: 34 }} />
                      </button>
                    </div>
                    <p className="trigger-what">
                      {tr.kind === "schedule" ? (
                        <>
                          <ScheduleWords tt={tt} trigger={tr} />
                          <span className="muted"> · {tr.timezone}</span>
                        </>
                      ) : (
                        <>
                          <code>…/hooks/{tr.token_prefix}…</code>
                          <span className="muted"> · {tr.signed ? tt.signed : tt.unsigned}</span>
                        </>
                      )}
                    </p>
                    <p className="trigger-meta muted">
                      {tr.kind === "schedule" && tr.enabled && tr.next_run_at && (
                        <span>
                          {tt.next}: {when.format(new Date(tr.next_run_at))}
                        </span>
                      )}
                      <span>
                        {tt.last}:{" "}
                        {tr.last_status ? (
                          <>
                            <span className={`trigger-dot trigger-${tr.last_status}`} aria-hidden="true" />
                            {tt.status[tr.last_status] ?? tr.last_status}
                            {tr.last_run_at && `, ${when.format(new Date(tr.last_run_at))}`}
                          </>
                        ) : (
                          tt.never
                        )}
                      </span>
                    </p>
                    {tr.last_error && tr.last_status !== "succeeded" && <p className="trigger-error">{tr.last_error}</p>}
                    {canEdit && (
                      <div className="access-actions">
                        {tr.kind === "webhook" && (
                          <button className="btn-text" onClick={() => rotate(tr)}>
                            {tt.rotate}
                          </button>
                        )}
                        <button className="btn-text danger-text" onClick={() => remove(tr)}>
                          {tt.remove}
                        </button>
                      </div>
                    )}
                  </li>
                ))}
              </ul>
            )}

            {canEdit && flow.live && !adding && (
              <button className="btn btn-quiet trigger-add" onClick={() => setAdding(true)}>
                {tt.add}
              </button>
            )}
            {canEdit && flow.live && adding && (
              <AddTrigger
                fields={fields}
                onCancel={() => setAdding(false)}
                onError={fail}
                onSubmit={async (body) => {
                  setError(null);
                  const res = await triggerApi.create(orbitId, flow.id, body);
                  setList((cur) => [...(cur ?? []), res.trigger]);
                  if (res.webhook) setIssued(res.webhook);
                  setAdding(false);
                }}
              />
            )}
          </>
        )}
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
      </section>
    </m.div>
  );
}

/** ScheduleWords says when a schedule runs; the cron string when words fail or would repeat the name. */
function ScheduleWords({ tt, trigger }: { tt: TriggerText; trigger: Trigger }) {
  const words = describeCron(tt, trigger.cron ?? "");
  return words && words !== trigger.name ? <>{words}</> : <code>{trigger.cron}</code>;
}

function Example({ text }: { text: string }) {
  const tt = useTriggerText();
  const [done, setDone] = useState(false);
  return (
    <div className="trigger-example">
      <pre>{text}</pre>
      <button
        className="btn-text"
        onClick={async () => {
          await navigator.clipboard?.writeText(text).catch(() => undefined);
          setDone(true);
          window.setTimeout(() => setDone(false), 1600);
        }}
      >
        {done ? tt.copied : tt.copy}
      </button>
    </div>
  );
}

// ---- form ----

type Preset = "hourly" | "daily" | "weekly" | "custom";

function AddTrigger({
  fields,
  onCancel,
  onError,
  onSubmit,
}: {
  fields: StartField[];
  onCancel: () => void;
  onError: (e: unknown) => void;
  onSubmit: (body: TriggerInput) => Promise<void>;
}) {
  const tt = useTriggerText();
  const [kind, setKind] = useState<"schedule" | "webhook">("schedule");
  const [name, setName] = useState("");
  const [preset, setPreset] = useState<Preset>("daily");
  const [time, setTime] = useState("09:00");
  const [weekday, setWeekday] = useState(1);
  const [cron, setCron] = useState("0 9 * * 1-5");
  const [zone, setZone] = useState(browserZone);
  const [values, setValues] = useState<Record<string, string | boolean>>({});
  const [sign, setSign] = useState(true);
  const [busy, setBusy] = useState(false);
  const zones = useMemo(allZones, []);

  const spec = (): string => {
    const [h, mi] = time.split(":").map((v) => Number(v) || 0);
    switch (preset) {
      case "hourly":
        return "0 * * * *";
      case "daily":
        return `${mi} ${h} * * *`;
      case "weekly":
        return `${mi} ${h} * * ${weekday}`;
      default:
        return cron.trim();
    }
  };

  const inputs = (): Record<string, unknown> => {
    const out: Record<string, unknown> = {};
    for (const f of fields) {
      const v = values[f.name];
      if (f.type === "checkbox") {
        if (v !== undefined) out[f.name] = Boolean(v);
        continue;
      }
      if (typeof v !== "string" || v.trim() === "") continue;
      out[f.name] = f.type === "number" ? Number(v) : v;
    }
    return out;
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    try {
      const body: TriggerInput = { kind, inputs: inputs() };
      const s = spec();
      body.name = name.trim() || (kind === "schedule" ? (describeCron(tt, s) ?? s) : tt.kinds.webhook);
      if (kind === "schedule") {
        body.cron = s;
        body.timezone = zone.trim();
      } else {
        body.signed = sign;
      }
      await onSubmit(body);
    } catch (err) {
      onError(err);
    } finally {
      setBusy(false);
    }
  };

  return (
    <m.form className="trigger-form" onSubmit={submit} initial={{ opacity: 0, y: -4 }} animate={{ opacity: 1, y: 0 }}>
      <div className="segmented" role="radiogroup" aria-label={tt.add}>
        {(["schedule", "webhook"] as const).map((k) => (
          <button key={k} type="button" role="radio" aria-checked={kind === k} onClick={() => setKind(k)}>
            {tt.kinds[k]}
          </button>
        ))}
      </div>

      <label className="field">
        <span className="field-label">{tt.name}</span>
        <input value={name} maxLength={80} placeholder={tt.namePlaceholder} onChange={(e) => setName(e.target.value)} />
      </label>

      {kind === "schedule" ? (
        <>
          <div className="field">
            <span className="field-label">{tt.when}</span>
            <div className="segmented" role="radiogroup" aria-label={tt.when}>
              {(["hourly", "daily", "weekly", "custom"] as const).map((p) => (
                <button key={p} type="button" role="radio" aria-checked={preset === p} onClick={() => setPreset(p)}>
                  {tt.presets[p]}
                </button>
              ))}
            </div>
          </div>
          {(preset === "daily" || preset === "weekly") && (
            <div className="trigger-row">
              {preset === "weekly" && (
                <label className="field">
                  <span className="field-label">{tt.weekday}</span>
                  <select value={weekday} onChange={(e) => setWeekday(Number(e.target.value))}>
                    {[1, 2, 3, 4, 5, 6, 0].map((d) => (
                      <option key={d} value={d}>
                        {tt.weekdays[d]}
                      </option>
                    ))}
                  </select>
                </label>
              )}
              <label className="field">
                <span className="field-label">{tt.time}</span>
                <input type="time" value={time} required onChange={(e) => setTime(e.target.value)} />
              </label>
            </div>
          )}
          {preset === "custom" && (
            <label className="field">
              <span className="field-label">{tt.cron}</span>
              <input className="trigger-mono" value={cron} maxLength={100} required spellCheck={false} onChange={(e) => setCron(e.target.value)} />
              <span className="field-hint">{tt.cronHint}</span>
            </label>
          )}
          <label className="field">
            <span className="field-label">{tt.timezone}</span>
            <input value={zone} list="trigger-zones" required spellCheck={false} onChange={(e) => setZone(e.target.value)} />
            {zones.length > 0 && (
              <datalist id="trigger-zones">
                {zones.map((z) => (
                  <option key={z} value={z} />
                ))}
              </datalist>
            )}
          </label>
        </>
      ) : (
        <label className="check">
          <input type="checkbox" checked={sign} onChange={(e) => setSign(e.target.checked)} />
          <span>
            {tt.sign}
            <span className="field-hint check-hint">{tt.signHint}</span>
          </span>
        </label>
      )}

      <fieldset className="trigger-inputs">
        <legend className="field-label">{tt.inputs}</legend>
        {fields.length === 0 ? (
          <p className="field-hint">{tt.noInputs}</p>
        ) : (
          <>
            <p className="field-hint">{kind === "schedule" ? tt.inputsScheduleHint : tt.inputsWebhookHint}</p>
            {fields.map((f) => (
              <InputValue
                key={f.name}
                field={f}
                required={kind === "schedule" && Boolean(f.required)}
                value={values[f.name]}
                onChange={(v) => setValues((cur) => ({ ...cur, [f.name]: v }))}
              />
            ))}
          </>
        )}
      </fieldset>

      <div className="access-actions">
        <button className="btn btn-primary" type="submit" disabled={busy}>
          {busy ? tt.creating : tt.create}
        </button>
        <button className="btn-text" type="button" onClick={onCancel}>
          {tt.cancel}
        </button>
      </div>
    </m.form>
  );
}

function InputValue({
  field,
  required,
  value,
  onChange,
}: {
  field: StartField;
  required: boolean;
  value: string | boolean | undefined;
  onChange: (v: string | boolean) => void;
}) {
  const label = field.label || field.name;
  if (field.type === "checkbox") {
    return (
      <label className="check">
        <input type="checkbox" checked={Boolean(value)} onChange={(e) => onChange(e.target.checked)} />
        {label}
      </label>
    );
  }
  const text = typeof value === "string" ? value : "";
  return (
    <label className="field">
      <span className="field-label">
        {label}
        {required && <span aria-hidden="true"> *</span>}
      </span>
      {field.type === "select" ? (
        <select value={text} required={required} onChange={(e) => onChange(e.target.value)}>
          <option value="">—</option>
          {(field.options ?? []).map((o) => (
            <option key={o} value={o}>
              {o}
            </option>
          ))}
        </select>
      ) : field.type === "paragraph" || field.type === "json" ? (
        <textarea value={text} rows={3} required={required} spellCheck={field.type !== "json"} onChange={(e) => onChange(e.target.value)} />
      ) : (
        <input
          type={field.type === "number" ? "number" : "text"}
          step={field.type === "number" ? "any" : undefined}
          value={text}
          required={required}
          onChange={(e) => onChange(e.target.value)}
        />
      )}
    </label>
  );
}
