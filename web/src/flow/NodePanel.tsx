import { useEffect, useMemo, useState, type ReactNode } from "react";
import { api, type AgentConfig, type Connector, type FlowGraph, type FlowIssue, type FlowKind, type FlowNode, type Knowledge, type OrbitChannels, type Provider } from "../api";
import { KnowledgePicker } from "../pages/KnowledgePicker";
import { ModelPicker } from "../pages/ModelPicker";
import { ToolsPicker } from "../pages/ToolsPicker";
import { outputsOf, variablesFor, type Var } from "./model";
import { Glyph } from "./NodeCard";
import { AgentPicker } from "../agents/AgentPicker";
import { RefField, VarsContext } from "./RefField";
import type { RunView } from "./RunPanel";
import { StepRun } from "./StepRun";
import type { Overrides } from "./varModel";
import { fieldLabel, useFlowText, type FlowText } from "./strings";

type D = Record<string, unknown>;
type Named = { name: string; value: string };
type Field = { name: string; type: string; description?: string; required?: boolean };

const arr = <T,>(v: unknown): T[] => (Array.isArray(v) ? (v as T[]) : []);
const str = (v: unknown) => (typeof v === "string" ? v : "");
const num = (v: unknown, d = 0) => (typeof v === "number" && Number.isFinite(v) ? v : d);

export function NodePanel(props: {
  orbitId: string;
  providers: Provider[];
  graph: FlowGraph;
  kind: FlowKind;
  node: FlowNode;
  issues: FlowIssue[];
  readOnly: boolean;
  onChange: (n: FlowNode) => void;
  onRename: (from: string, to: string) => boolean;
  onDelete: () => void;
  onDuplicate: () => void;
  flowId: string;
  view: RunView;
  beforeRun: () => Promise<boolean>;
  /** The flow's environment variables, offered as {{env.NAME}} in every field. */
  env?: { name: string; type: string }[];
  /** Values changed in the variable inspector, used as the inputs of a single-step run. */
  overrides?: Overrides;
}) {
  const { orbitId, providers, graph, kind, node, issues, readOnly, onChange, onRename, onDelete, onDuplicate, flowId, view, beforeRun, env, overrides } = props;
  const ft = useFlowText();
  const vars = useMemo(
    () => variablesFor(graph, kind, node.id, ft.sys, [ft.loopItem, ft.loopIndex], env),
    [graph, kind, node.id, ft, env],
  );
  const d = node.data;
  const set = (patch: D) => onChange({ ...node, data: { ...d, ...patch } });
  const bad = (field: string) => issues.some((i) => i.severity === "error" && i.field === field);
  const [idDraft, setIdDraft] = useState(node.id);
  useEffect(() => setIdDraft(node.id), [node.id]);

  const ctx: Ctx = { d, set, bad, ft, orbitId, providers, graph };
  return (
    <VarsContext.Provider value={vars}>
      <fieldset className="node-panel" disabled={readOnly}>
        <div className="panel-title-row">
          <span className="node-glyph" data-group="">
            <Glyph type={node.type} />
          </span>
          <input
            className="panel-title"
            aria-label={ft.title}
            value={node.title}
            maxLength={60}
            onChange={(e) => onChange({ ...node, title: e.target.value })}
          />
        </div>
        <p className="muted panel-kind">{ft.kinds[node.type]?.[1]}</p>
        <label className="field">
          <span className="field-label">{ft.id}</span>
          <input
            className="mono"
            value={idDraft}
            maxLength={40}
            aria-invalid={!/^[A-Za-z][A-Za-z0-9_]*$/.test(idDraft) || undefined}
            onChange={(e) => setIdDraft(e.target.value.replace(/[^A-Za-z0-9_]/g, ""))}
            onBlur={() => {
              if (idDraft !== node.id && !onRename(node.id, idDraft)) setIdDraft(node.id);
            }}
            onKeyDown={(e) => e.key === "Enter" && (e.currentTarget as HTMLInputElement).blur()}
          />
          <span className="field-hint">{ft.idHint}</span>
        </label>

        {issues.length > 0 && (
          <ul className="panel-issues">
            {issues.map((i, k) => (
              <li key={k} data-severity={i.severity}>
                {ft.issue[i.code] ?? i.message}
                {i.ref ? ` (${i.ref})` : i.field ? `: ${fieldLabel(ft, i.field)}` : ""}
              </li>
            ))}
          </ul>
        )}

        <Settings node={node} ctx={ctx} kind={kind} />

        {!["start", "end", "answer", "variables", "merge", "if_else", "human"].includes(node.type) && (
          <ErrorPolicy node={node} onChange={onChange} ft={ft} />
        )}

        {!readOnly && <StepRun orbitId={orbitId} flowId={flowId} kind={kind} graph={graph} node={node} view={view} beforeRun={beforeRun} overrides={overrides} />}

        {!readOnly && node.type !== "start" && (
          <div className="panel-actions">
            <button type="button" className="btn btn-quiet" onClick={onDuplicate}>
              {ft.duplicate}
            </button>
            <button type="button" className="btn btn-quiet btn-danger" onClick={onDelete}>
              {ft.deleteStep}
            </button>
          </div>
        )}
      </fieldset>
    </VarsContext.Provider>
  );
}

type Ctx = {
  d: D;
  set: (p: D) => void;
  bad: (f: string) => boolean;
  ft: FlowText;
  orbitId: string;
  providers: Provider[];
  graph: FlowGraph;
};

function Section({ title, children, hint }: { title: string; children: ReactNode; hint?: string }) {
  return (
    <section className="panel-section">
      <h3>{title}</h3>
      {hint && <p className="field-hint">{hint}</p>}
      {children}
    </section>
  );
}

function Settings({ node, ctx, kind }: { node: FlowNode; ctx: Ctx; kind: FlowKind }) {
  const { d, set, bad, ft, orbitId, providers } = ctx;
  const model = (
    <ModelPicker
      orbitId={orbitId}
      providers={providers}
      credentialId={str(d.credential_id)}
      model={str(d.model)}
      onChange={(credential_id, model) => set({ credential_id, model })}
    />
  );
  switch (node.type) {
    case "start":
      return kind === "chat" && arr(d.inputs).length === 0 ? (
        <>
          <p className="muted">{`{{sys.query}}: ${ft.sys.query}`}</p>
          <InputFields list={arr<FormDef>(d.inputs)} onChange={(inputs) => set({ inputs })} ft={ft} title={ft.inputs} />
        </>
      ) : (
        <InputFields list={arr<FormDef>(d.inputs)} onChange={(inputs) => set({ inputs })} ft={ft} title={ft.inputs} />
      );
    case "end":
      return (
        <Section title={ft.outputsTitle}>
          <NamedList items={arr<Named>(d.outputs)} onChange={(outputs) => set({ outputs })} ft={ft} field="outputs" bad={bad} />
        </Section>
      );
    case "answer":
      return <RefField label={ft.answerText} value={str(d.text)} rows={4} onChange={(text) => set({ text })} invalid={bad("text")} />;
    case "llm":
      return (
        <>
          {model}
          <RefField label={ft.system} value={str(d.system)} rows={3} onChange={(system) => set({ system })} />
          <RefField label={ft.prompt} value={str(d.prompt)} rows={4} onChange={(prompt) => set({ prompt })} invalid={bad("prompt")} />
          <Params d={d} set={set} ft={ft} />
          {kind === "chat" && (
            <label className="check">
              <input type="checkbox" checked={Boolean(d.memory)} onChange={(e) => set({ memory: e.target.checked })} />
              {ft.memory}
            </label>
          )}
          <Segmented
            label={ft.output}
            value={str(d.output) || "text"}
            options={[
              ["text", ft.outputText],
              ["json", ft.outputJson],
            ]}
            onChange={(output) => set({ output })}
          />
          {d.output === "json" && <FieldList items={arr<Field>(d.fields)} onChange={(fields) => set({ fields })} ft={ft} />}
        </>
      );
    case "knowledge":
      return (
        <>
          <KnowledgePicker
            orbitId={orbitId}
            value={{ libraries: arr<string>(d.libraries), top_k: num(d.top_k, 4), min_score: num(d.min_score), filter: d.filter } as Knowledge}
            onChange={(k) => set({ libraries: k.libraries, top_k: k.top_k, min_score: k.min_score, filter: k.filter })}
            filterHint={ft.kbFilterHint}
            stepHint={ft.kbStepHint}
            filterValueInput={(v, onValue, label) => (
              <RefField value={v} single onChange={onValue} placeholder={label} />
            )}
          />
          <RefField label={ft.query} value={str(d.query)} rows={2} onChange={(query) => set({ query })} invalid={bad("query")} />
          <div className="field-pair">
            <NumberField label={ft.topK} value={num(d.top_k, 4)} min={1} max={20} onChange={(top_k) => set({ top_k })} />
            <NumberField label={ft.minScore} value={num(d.min_score)} min={0} max={1} step={0.05} onChange={(min_score) => set({ min_score })} />
          </div>
        </>
      );
    case "if_else":
      return <Cases d={d} set={set} ft={ft} />;
    case "code":
    case "python":
      return (
        <>
          {node.type !== "python" && (
            <label className="field">
              <span className="field-label">{ft.codeLang}</span>
              <select value={str(d.language) || "javascript"} onChange={(e) => set({ language: e.target.value === "typescript" ? "typescript" : "javascript" })}>
                {Object.entries(ft.codeLangs).map(([k, v]) => (
                  <option key={k} value={k}>
                    {v}
                  </option>
                ))}
              </select>
            </label>
          )}
          <label className="field">
            <span className="field-label">{node.type === "python" ? ft.pythonCode : ft.code}</span>
            <textarea
              className="code-area"
              spellCheck={false}
              rows={10}
              value={str(d.code)}
              aria-invalid={bad("code") || undefined}
              onChange={(e) => set({ code: e.target.value })}
              onKeyDown={(e) => {
                if (e.key === "Tab") {
                  e.preventDefault();
                  const el = e.currentTarget;
                  const s = el.selectionStart;
                  const tab = node.type === "python" ? "    " : "  ";
                  const v = el.value.slice(0, s) + tab + el.value.slice(el.selectionEnd);
                  set({ code: v });
                  requestAnimationFrame(() => el.setSelectionRange(s + tab.length, s + tab.length));
                }
              }}
            />
            <span className="field-hint">{node.type === "python" ? ft.pythonHint : ft.codeHint}</span>
            {node.type !== "python" && str(d.language) === "typescript" && <span className="field-hint">{ft.codeTsHint}</span>}
          </label>
          <Section title={ft.codeInputs}>
            <NamedList items={arr<Named>(d.inputs)} onChange={(inputs) => set({ inputs })} ft={ft} field="inputs" bad={bad} />
          </Section>
          <Section title={ft.codeOutputs}>
            <OutputList items={arr<{ name: string; type: string }>(d.outputs)} onChange={(outputs) => set({ outputs })} ft={ft} />
          </Section>
          <NumberField label={ft.timeout} value={num(d.timeout_ms, 5000)} min={100} max={30000} step={100} onChange={(timeout_ms) => set({ timeout_ms })} />
        </>
      );
    case "template":
      return (
        <>
          <Section title={ft.templateVars}>
            <NamedList items={arr<Named>(d.inputs)} onChange={(inputs) => set({ inputs })} ft={ft} field="inputs" bad={bad} />
          </Section>
          <label className="field">
            <span className="field-label">{ft.template}</span>
            <textarea
              className="code-area"
              rows={8}
              spellCheck={false}
              value={str(d.template)}
              aria-invalid={bad("template") || undefined}
              onChange={(e) => set({ template: e.target.value })}
            />
            <span className="field-hint">{ft.templateHint}</span>
          </label>
        </>
      );
    case "http":
      return <HttpSettings d={d} set={set} ft={ft} bad={bad} />;
    case "variables":
      return (
        <Section title={ft.vars}>
          <NamedList items={arr<Named>(d.vars)} onChange={(vars) => set({ vars })} ft={ft} field="vars" bad={bad} />
        </Section>
      );
    case "merge":
      return (
        <Section title={ft.sources} hint={ft.sourcesHint}>
          {arr<string>(d.sources).map((s, i) => (
            <div key={i} className="row-with-remove">
              <RefField value={s} single onChange={(v) => set({ sources: arr<string>(d.sources).map((x, j) => (j === i ? v : x)) })} />
              <RemoveButton ft={ft} onClick={() => set({ sources: arr<string>(d.sources).filter((_, j) => j !== i) })} />
            </div>
          ))}
          <AddButton ft={ft} onClick={() => set({ sources: [...arr<string>(d.sources), ""] })} />
        </Section>
      );
    case "classifier":
      return (
        <>
          {model}
          <RefField label={ft.input} value={str(d.input)} rows={2} onChange={(input) => set({ input })} invalid={bad("input")} />
          <Section title={ft.classes}>
            {arr<{ id: string; name: string }>(d.classes).map((c, i, list) => (
              <div key={i} className="row-with-remove">
                <input
                  value={c.name}
                  aria-label={ft.classes}
                  aria-invalid={bad(`classes.${i}.name`) || undefined}
                  onChange={(e) => set({ classes: list.map((x, j) => (j === i ? { ...x, name: e.target.value } : x)) })}
                />
                <RemoveButton ft={ft} onClick={() => set({ classes: list.filter((_, j) => j !== i) })} />
              </div>
            ))}
            <AddButton
              ft={ft}
              onClick={() => {
                const list = arr<{ id: string; name: string }>(d.classes);
                let k = list.length + 1;
                while (list.some((c) => c.id === `c${k}`)) k++;
                set({ classes: [...list, { id: `c${k}`, name: "" }] });
              }}
            />
          </Section>
          <RefField label={ft.instructions} value={str(d.instructions)} rows={2} onChange={(instructions) => set({ instructions })} />
        </>
      );
    case "extractor":
      return (
        <>
          {model}
          <RefField label={ft.input} value={str(d.input)} rows={2} onChange={(input) => set({ input })} invalid={bad("input")} />
          <Section title={ft.fields}>
            <FieldList items={arr<Field>(d.fields)} onChange={(fields) => set({ fields })} ft={ft} />
          </Section>
          <RefField label={ft.instructions} value={str(d.instructions)} rows={2} onChange={(instructions) => set({ instructions })} />
        </>
      );
    case "loop":
      return (
        <>
          <RefField label={ft.items} value={str(d.items)} single onChange={(items) => set({ items })} invalid={bad("items")} hint={ft.loopHint.replace(/loop|цикл/, node.id)} />
          <LoopOutput node={node} ctx={ctx} />
          <label className="check">
            <input type="checkbox" checked={Boolean(d.parallel)} onChange={(e) => set({ parallel: e.target.checked })} />
            {ft.parallel}
          </label>
          {Boolean(d.parallel) && (
            <NumberField label={ft.concurrency} value={num(d.concurrency, 4)} min={1} max={10} onChange={(concurrency) => set({ concurrency })} />
          )}
          <Segmented
            label={ft.onItemError}
            value={str(d.on_item_error) || "fail"}
            options={[
              ["fail", ft.itemFail],
              ["skip", ft.itemSkip],
            ]}
            onChange={(on_item_error) => set({ on_item_error })}
          />
        </>
      );
    case "tool":
      return <ToolSettings ctx={ctx} />;
    case "human":
      return <HumanSettings node={node} ctx={ctx} />;
    case "doc_extract":
      return (
        <>
          <RefField
            label={ft.docSource}
            value={str(d.source)}
            single
            placeholder="https://example.com/report.pdf"
            hint={ft.docSourceHint}
            onChange={(source) => set({ source })}
            invalid={bad("source")}
          />
          <RefField label={ft.docFilename} value={str(d.filename)} single hint={ft.docFilenameHint} onChange={(filename) => set({ filename })} />
          <NumberField label={ft.docMaxChars} value={num(d.max_chars, 50000)} min={1} max={500000} step={1000} onChange={(max_chars) => set({ max_chars })} />
        </>
      );
    case "list_op":
      return (
        <>
          <RefField label={ft.items} value={str(d.items)} single onChange={(items) => set({ items })} invalid={bad("items")} />
          <ListOps d={d} set={set} ft={ft} bad={bad} />
        </>
      );
    case "agent_app":
      return (
        <>
          <AgentPicker orbitId={orbitId} value={str(d.agent_id)} onChange={(agent_id) => set({ agent_id })} invalid={bad("agent_id")} />
          <RefField label={ft.agentAppInput} value={str(d.input)} rows={3} onChange={(input) => set({ input })} invalid={bad("input")} />
        </>
      );
    case "agent":
      return (
        <>
          {model}
          <RefField label={ft.system} value={str(d.instructions)} rows={3} onChange={(instructions) => set({ instructions })} />
          <RefField label={ft.prompt} value={str(d.prompt)} rows={3} onChange={(prompt) => set({ prompt })} invalid={bad("prompt")} />
          <ToolsPicker
            orbitId={orbitId}
            value={{ tools: arr(d.tools), max_steps: num(d.max_steps, 5) } as AgentConfig}
            onChange={(a) => set({ tools: a.tools, max_steps: a.max_steps ?? num(d.max_steps, 5) })}
          />
          <NumberField label={ft.maxSteps} value={num(d.max_steps, 5)} min={1} max={20} onChange={(max_steps) => set({ max_steps })} />
        </>
      );
  }
  return null;
}

/** The loop result is read inside each iteration, so it offers the inner steps' values. */
function LoopOutput({ node, ctx }: { node: FlowNode; ctx: Ctx }) {
  const { d, set, ft, bad, graph } = ctx;
  const inner = useMemo(() => {
    const out: Var[] = [
      { ref: `${node.id}.item`, node: node.id, nodeTitle: node.title, field: "item", type: "any", hint: ft.loopItem },
      { ref: `${node.id}.index`, node: node.id, nodeTitle: node.title, field: "index", type: "number", hint: ft.loopIndex },
    ];
    for (const n of graph.nodes.filter((x) => x.parent === node.id)) {
      for (const o of outputsOf(n)) out.push({ ref: `${n.id}.${o.name}`, node: n.id, nodeTitle: n.title, field: o.name, type: o.type });
    }
    return out;
  }, [graph, node.id, node.title, ft]);
  return (
    <VarsContext.Provider value={inner}>
      <RefField label={ft.loopOutput} value={str(d.output)} single onChange={(output) => set({ output })} invalid={bad("output")} />
    </VarsContext.Provider>
  );
}

type FormDef = { name: string; label: string; type: string; required: boolean; options?: string[]; max_length?: number };

/** The editor for a form's fields: the start step's inputs and the human step's form. */
function InputFields(props: { list: FormDef[]; onChange: (v: FormDef[]) => void; ft: FlowText; title: string; hint?: string }) {
  const { list, onChange, ft, title, hint } = props;
  const upd = (i: number, p: Partial<FormDef>) => onChange(list.map((f, j) => (j === i ? { ...f, ...p } : f)));
  const types: [string, string][] = [
    ["text", "text"],
    ["paragraph", "paragraph"],
    ["number", "number"],
    ["select", "select"],
    ["checkbox", "checkbox"],
    ["json", "json"],
  ];
  return (
    <Section title={title} hint={hint}>
      {list.map((f, i) => (
        <div key={i} className="input-def">
          <div className="field-pair">
            <label className="field">
              <span className="field-label">{ft.name}</span>
              <input className="mono" value={f.name} onChange={(e) => upd(i, { name: e.target.value.replace(/[^A-Za-z0-9_]/g, "") })} />
            </label>
            <label className="field">
              <span className="field-label">{ft.type}</span>
              <select value={f.type} onChange={(e) => upd(i, { type: e.target.value })}>
                {types.map(([v, l]) => (
                  <option key={v} value={v}>
                    {l}
                  </option>
                ))}
              </select>
            </label>
          </div>
          <label className="field">
            <span className="field-label">{ft.label}</span>
            <input value={f.label} onChange={(e) => upd(i, { label: e.target.value })} />
          </label>
          {f.type === "select" && (
            <label className="field">
              <span className="field-label">{ft.options}</span>
              <textarea rows={3} value={(f.options ?? []).join("\n")} onChange={(e) => upd(i, { options: e.target.value.split("\n") })} />
            </label>
          )}
          <div className="row-with-remove">
            <label className="check">
              <input type="checkbox" checked={f.required} onChange={(e) => upd(i, { required: e.target.checked })} />
              {ft.required}
            </label>
            <RemoveButton ft={ft} onClick={() => onChange(list.filter((_, j) => j !== i))} />
          </div>
        </div>
      ))}
      <AddButton
        ft={ft}
        onClick={() => {
          let k = list.length + 1;
          while (list.some((f) => f.name === `field${k}`)) k++;
          onChange([...list, { name: `field${k}`, label: "", type: "text", required: false }]);
        }}
      />
    </Section>
  );
}

// The orbit's notification channels, asked once per orbit; null when the server cannot tell.
const channelsCache = new Map<string, Promise<OrbitChannels | null>>();
function loadChannels(orbitId: string): Promise<OrbitChannels | null> {
  let p = channelsCache.get(orbitId);
  if (!p) {
    p = api.orbitChannels(orbitId).catch(() => null);
    channelsCache.set(orbitId, p);
    // A failed or changed answer is asked again next time the step is opened.
    p.then(() => window.setTimeout(() => channelsCache.delete(orbitId), 30000));
  }
  return p;
}

const TIMEOUT_MIN = 1;
const TIMEOUT_MAX = 720;

/** Settings of «Ждать человека»: the form, how long to wait and whom to tell. */
function HumanSettings({ node, ctx }: { node: FlowNode; ctx: Ctx }) {
  const { d, set, bad, ft, orbitId } = ctx;
  const [channels, setChannels] = useState<OrbitChannels | null | undefined>(undefined);
  useEffect(() => {
    let live = true;
    loadChannels(orbitId).then((c) => live && setChannels(c));
    return () => {
      live = false;
    };
  }, [orbitId]);
  const notify = (d.notify && typeof d.notify === "object" ? d.notify : {}) as { email?: string; telegram_chat?: string };
  const setNotify = (p: { email?: string; telegram_chat?: string }) => set({ notify: { email: notify.email ?? "", telegram_chat: notify.telegram_chat ?? "", ...p } });
  const hours = num(d.timeout_hours, 72);
  const onTimeout = str(d.on_timeout) || "fail";
  const missing = channels ? !channels.email?.configured || !channels.telegram?.configured : true;
  return (
    <>
      <RefField label={ft.humanTitle} value={str(d.title)} single hint={ft.humanTitleHint} onChange={(title) => set({ title })} invalid={bad("title")} />
      <RefField label={ft.humanMessage} value={str(d.message)} rows={4} hint={ft.humanMessageHint} onChange={(message) => set({ message })} invalid={bad("message")} />
      <InputFields list={arr<FormDef>(d.fields)} onChange={(fields) => set({ fields })} ft={ft} title={ft.humanFields} hint={ft.humanFieldsHint(node.id)} />
      <label className="field">
        <span className="field-label">{ft.submitLabel}</span>
        <input value={str(d.submit_label)} maxLength={40} placeholder={ft.submitLabelDefault} aria-invalid={bad("submit_label") || undefined} onChange={(e) => set({ submit_label: e.target.value })} />
      </label>
      <div className="human-timeout">
        <NumberField label={ft.timeoutHours} value={hours} min={TIMEOUT_MIN} max={TIMEOUT_MAX} onChange={(timeout_hours) => set({ timeout_hours })} />
        <div className="segmented" role="radiogroup" aria-label={ft.timeoutHours}>
          {ft.timeoutPresets.map(([h, l]) => (
            <button key={h} type="button" role="radio" aria-checked={hours === h} onClick={() => set({ timeout_hours: h })}>
              {l}
            </button>
          ))}
        </div>
      </div>
      <Segmented
        label={ft.onTimeout}
        value={onTimeout}
        options={[
          ["fail", ft.onTimeoutFail],
          ["branch", ft.onTimeoutBranch],
        ]}
        onChange={(on_timeout) => set({ on_timeout })}
      />
      {onTimeout === "branch" && <p className="field-hint">{ft.onTimeoutBranchHint(node.id)}</p>}
      <Section title={ft.notifyTitle}>
        <RefField label={ft.notifyEmail} value={notify.email ?? ""} single placeholder="name@example.com" hint={ft.notifyEmailHint} onChange={(email) => setNotify({ email })} invalid={bad("notify.email")} />
        <RefField label={ft.notifyTelegram} value={notify.telegram_chat ?? ""} single placeholder="-1001234567890" hint={ft.notifyTelegramHint} onChange={(telegram_chat) => setNotify({ telegram_chat })} invalid={bad("notify.telegram_chat")} />
        {channels && (
          <ul className="channel-state">
            <li data-on={channels.email?.configured || undefined}>{channels.email?.configured ? ft.channelEmailOn(channels.email.from ?? "") : ft.channelEmailOff}</li>
            <li data-on={channels.telegram?.configured || undefined}>{channels.telegram?.configured ? ft.channelTelegramOn(channels.telegram.bot ?? "") : ft.channelTelegramOff}</li>
          </ul>
        )}
        {channels !== undefined && missing && <p className="field-hint">{ft.channelSetup}</p>}
        <p className="field-hint">{ft.linkInHistory}</p>
      </Section>
    </>
  );
}

function NamedList(props: { items: Named[]; onChange: (v: Named[]) => void; ft: FlowText; field: string; bad: (f: string) => boolean }) {
  const { items, onChange, ft, field, bad } = props;
  return (
    <div className="named-list">
      {items.map((it, i) => (
        <div key={i} className="named-row">
          <input
            className="mono named-name"
            aria-label={ft.name}
            placeholder={ft.name}
            value={it.name}
            aria-invalid={bad(`${field}.${i}`) || undefined}
            onChange={(e) => onChange(items.map((x, j) => (j === i ? { ...x, name: e.target.value.replace(/[^A-Za-z0-9_]/g, "") } : x)))}
          />
          <RefField value={it.value} single placeholder={ft.value} invalid={bad(`${field}.${i}.value`)} onChange={(v) => onChange(items.map((x, j) => (j === i ? { ...x, value: v } : x)))} />
          <RemoveButton ft={ft} onClick={() => onChange(items.filter((_, j) => j !== i))} />
        </div>
      ))}
      <AddButton
        ft={ft}
        onClick={() => {
          let k = items.length + 1;
          while (items.some((x) => x.name === `value${k}`)) k++;
          onChange([...items, { name: items.length ? `value${k}` : "value", value: "" }]);
        }}
      />
    </div>
  );
}

const fieldTypes = ["string", "number", "boolean", "array", "object"];

function FieldList({ items, onChange, ft }: { items: Field[]; onChange: (v: Field[]) => void; ft: FlowText }) {
  const upd = (i: number, p: Partial<Field>) => onChange(items.map((f, j) => (j === i ? { ...f, ...p } : f)));
  return (
    <div className="named-list">
      {items.map((f, i) => (
        <div key={i} className="input-def">
          <div className="field-pair">
            <input className="mono" aria-label={ft.name} placeholder={ft.name} value={f.name} onChange={(e) => upd(i, { name: e.target.value.replace(/[^A-Za-z0-9_]/g, "") })} />
            <select aria-label={ft.type} value={f.type} onChange={(e) => upd(i, { type: e.target.value })}>
              {fieldTypes.map((t) => (
                <option key={t}>{t}</option>
              ))}
            </select>
          </div>
          <input aria-label={ft.description} placeholder={ft.description} value={f.description ?? ""} onChange={(e) => upd(i, { description: e.target.value })} />
          <div className="row-with-remove">
            <label className="check">
              <input type="checkbox" checked={Boolean(f.required)} onChange={(e) => upd(i, { required: e.target.checked })} />
              {ft.required}
            </label>
            <RemoveButton ft={ft} onClick={() => onChange(items.filter((_, j) => j !== i))} />
          </div>
        </div>
      ))}
      <AddButton ft={ft} onClick={() => onChange([...items, { name: `field${items.length + 1}`, type: "string", required: true }])} />
    </div>
  );
}

function OutputList({ items, onChange, ft }: { items: { name: string; type: string }[]; onChange: (v: { name: string; type: string }[]) => void; ft: FlowText }) {
  return (
    <div className="named-list">
      {items.map((o, i) => (
        <div key={i} className="named-row">
          <input className="mono named-name" aria-label={ft.name} value={o.name} onChange={(e) => onChange(items.map((x, j) => (j === i ? { ...x, name: e.target.value.replace(/[^A-Za-z0-9_]/g, "") } : x)))} />
          <select aria-label={ft.type} value={o.type} onChange={(e) => onChange(items.map((x, j) => (j === i ? { ...x, type: e.target.value } : x)))}>
            {["any", ...fieldTypes].map((t) => (
              <option key={t}>{t}</option>
            ))}
          </select>
          <RemoveButton ft={ft} onClick={() => onChange(items.filter((_, j) => j !== i))} />
        </div>
      ))}
      <AddButton ft={ft} onClick={() => onChange([...items, { name: `out${items.length + 1}`, type: "any" }])} />
    </div>
  );
}

const unary = new Set(["empty", "not_empty", "is_true", "is_false"]);

function Cases({ d, set, ft }: { d: D; set: (p: D) => void; ft: FlowText }) {
  type Cond = { left: string; op: string; right: string };
  type C = { id: string; logic: string; conditions: Cond[] };
  const cases = arr<C>(d.cases);
  const upd = (i: number, c: C) => set({ cases: cases.map((x, j) => (j === i ? c : x)) });
  return (
    <>
      {cases.map((c, i) => (
        <section key={c.id} className="case-box">
          <div className="case-head">
            <h3>{ft.caseN(i)}</h3>
            {c.conditions.length > 1 && (
              <select aria-label="logic" value={c.logic} onChange={(e) => upd(i, { ...c, logic: e.target.value })}>
                <option value="and">{ft.logicAnd}</option>
                <option value="or">{ft.logicOr}</option>
              </select>
            )}
            {cases.length > 1 && <RemoveButton ft={ft} onClick={() => set({ cases: cases.filter((_, j) => j !== i) })} />}
          </div>
          {c.conditions.map((cond, k) => {
            const updCond = (p: Partial<Cond>) => upd(i, { ...c, conditions: c.conditions.map((x, j) => (j === k ? { ...x, ...p } : x)) });
            return (
              <div key={k} className="cond-row">
                <RefField value={cond.left} single placeholder="{{…}}" onChange={(left) => updCond({ left })} />
                <select aria-label="op" value={cond.op} onChange={(e) => updCond({ op: e.target.value })}>
                  {Object.entries(ft.ops).map(([v, l]) => (
                    <option key={v} value={v}>
                      {l}
                    </option>
                  ))}
                </select>
                {!unary.has(cond.op) && <RefField value={cond.right} single onChange={(right) => updCond({ right })} />}
                {c.conditions.length > 1 && <RemoveButton ft={ft} onClick={() => upd(i, { ...c, conditions: c.conditions.filter((_, j) => j !== k) })} />}
              </div>
            );
          })}
          <button type="button" className="btn-text" onClick={() => upd(i, { ...c, conditions: [...c.conditions, { left: "", op: "equals", right: "" }] })}>
            + {ft.addCondition}
          </button>
        </section>
      ))}
      <button
        type="button"
        className="btn btn-quiet"
        onClick={() => {
          let k = cases.length + 1;
          while (cases.some((c) => c.id === `case${k}`)) k++;
          set({ cases: [...cases, { id: `case${k}`, logic: "and", conditions: [{ left: "", op: "equals", right: "" }] }] });
        }}
      >
        {ft.addCase}
      </button>
      <p className="muted">{ft.elseBranch}: …</p>
    </>
  );
}

type ListOpRow = { kind: string; field?: string; op?: string; value?: string; order?: string; offset?: number; limit?: number | null };

const LIST_OP_KINDS = ["filter", "sort", "unique", "slice", "pluck"] as const;
const MAX_LIST_OPS = 10;

function ListOps({ d, set, ft, bad }: { d: D; set: (p: D) => void; ft: FlowText; bad: (f: string) => boolean }) {
  const ops = arr<ListOpRow>(d.ops);
  const upd = (i: number, p: Partial<ListOpRow>) => set({ ops: ops.map((o, j) => (j === i ? { ...o, ...p } : o)) });
  const move = (i: number, to: number) => {
    const next = [...ops];
    [next[i], next[to]] = [next[to], next[i]];
    set({ ops: next });
  };
  const fresh = (kind: string): ListOpRow => {
    switch (kind) {
      case "filter":
        return { kind, field: "", op: "equals", value: "" };
      case "sort":
        return { kind, field: "", order: "asc" };
      case "slice":
        return { kind, offset: 0, limit: 10 };
      default:
        return { kind, field: "" };
    }
  };
  return (
    <Section title={ft.listOps} hint={ft.listOpsHint}>
      {ops.map((o, i) => {
        const fieldInput = (
          <label className="field">
            <span className="field-label">{ft.listField}</span>
            <input
              className="mono"
              value={o.field ?? ""}
              placeholder={o.kind === "pluck" ? ft.listFieldNeeded : ft.listFieldItself}
              aria-invalid={bad(`ops.${i}.field`) || undefined}
              onChange={(e) => upd(i, { field: e.target.value.replace(/[{}\s]/g, "") })}
            />
          </label>
        );
        return (
          <section key={i} className="op-box" data-invalid={bad(`ops.${i}.kind`) || undefined}>
            <div className="op-head">
              <span className="op-n">{i + 1}</span>
              <h3>{ft.listOpKinds[o.kind] ?? o.kind}</h3>
              <button type="button" className="btn-icon" aria-label={ft.moveUp} title={ft.moveUp} disabled={i === 0} onClick={() => move(i, i - 1)}>
                ↑
              </button>
              <button type="button" className="btn-icon" aria-label={ft.moveDown} title={ft.moveDown} disabled={i === ops.length - 1} onClick={() => move(i, i + 1)}>
                ↓
              </button>
              <RemoveButton ft={ft} onClick={() => set({ ops: ops.filter((_, j) => j !== i) })} />
            </div>
            {o.kind === "filter" && (
              <>
                {fieldInput}
                <label className="field">
                  <span className="field-label">{ft.listCompare}</span>
                  <select value={o.op ?? "equals"} aria-invalid={bad(`ops.${i}.op`) || undefined} onChange={(e) => upd(i, { op: e.target.value })}>
                    {Object.entries(ft.ops).map(([v, l]) => (
                      <option key={v} value={v}>
                        {l}
                      </option>
                    ))}
                  </select>
                </label>
                {!unary.has(o.op ?? "") && (
                  <RefField value={o.value ?? ""} single placeholder={ft.value} invalid={bad(`ops.${i}.value`)} onChange={(value) => upd(i, { value })} />
                )}
              </>
            )}
            {o.kind === "sort" && (
              <>
                {fieldInput}
                <label className="field">
                  <span className="field-label">{ft.sortOrder}</span>
                  <select value={o.order || "asc"} aria-invalid={bad(`ops.${i}.order`) || undefined} onChange={(e) => upd(i, { order: e.target.value })}>
                    <option value="asc">{ft.sortAsc}</option>
                    <option value="desc">{ft.sortDesc}</option>
                  </select>
                </label>
              </>
            )}
            {(o.kind === "unique" || o.kind === "pluck") && fieldInput}
            {o.kind === "slice" && (
              <div className="field-pair">
                <NumberField label={ft.sliceOffset} value={num(o.offset)} min={0} max={1000000} onChange={(offset) => upd(i, { offset })} />
                <label className="field">
                  <span className="field-label">{ft.sliceLimit}</span>
                  <input
                    type="number"
                    min={0}
                    step={1}
                    value={typeof o.limit === "number" ? o.limit : ""}
                    placeholder={ft.sliceLimitAll}
                    aria-invalid={bad(`ops.${i}.limit`) || undefined}
                    onChange={(e) => {
                      const v = e.target.value === "" ? null : Math.max(0, Math.floor(Number(e.target.value)));
                      if (v === null || Number.isFinite(v)) upd(i, { limit: v });
                    }}
                  />
                </label>
              </div>
            )}
          </section>
        );
      })}
      {ops.length < MAX_LIST_OPS && (
        <div className="op-add">
          {LIST_OP_KINDS.map((k) => (
            <button key={k} type="button" className="btn-text" onClick={() => set({ ops: [...ops, fresh(k)] })}>
              + {ft.listOpKinds[k]}
            </button>
          ))}
        </div>
      )}
    </Section>
  );
}

function HttpSettings({ d, set, ft, bad }: { d: D; set: (p: D) => void; ft: FlowText; bad: (f: string) => boolean }) {
  const bodyType = str(d.body_type) || "none";
  return (
    <>
      <div className="http-line">
        <select aria-label={ft.method} value={str(d.method) || "GET"} onChange={(e) => set({ method: e.target.value })}>
          {["GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"].map((m) => (
            <option key={m}>{m}</option>
          ))}
        </select>
        <RefField value={str(d.url)} single placeholder="https://api.example.com/items" onChange={(url) => set({ url })} invalid={bad("url")} />
      </div>
      <Section title={ft.queryParams}>
        <NamedList items={arr<Named>(d.query)} onChange={(query) => set({ query })} ft={ft} field="query" bad={bad} />
      </Section>
      <Section title={ft.headers}>
        <NamedList items={arr<Named>(d.headers)} onChange={(headers) => set({ headers })} ft={ft} field="headers" bad={bad} />
      </Section>
      <Segmented
        label={ft.body}
        value={bodyType}
        options={[
          ["none", ft.bodyNone],
          ["json", ft.bodyJson],
          ["form", ft.bodyForm],
          ["text", ft.bodyText],
        ]}
        onChange={(body_type) => set({ body_type })}
      />
      {(bodyType === "json" || bodyType === "text") && <RefField value={str(d.body)} rows={5} mono onChange={(body) => set({ body })} />}
      {bodyType === "form" && <NamedList items={arr<Named>(d.form)} onChange={(form) => set({ form })} ft={ft} field="form" bad={bad} />}
      <div className="field-pair">
        <NumberField label={ft.timeoutS} value={num(d.timeout_s, 30)} min={1} max={120} onChange={(timeout_s) => set({ timeout_s })} />
        <label className="check">
          <input type="checkbox" checked={d.fail_on_status !== false} onChange={(e) => set({ fail_on_status: e.target.checked })} />
          {ft.failOnStatus}
        </label>
      </div>
    </>
  );
}

function ToolSettings({ ctx }: { ctx: Ctx }) {
  const { d, set, ft, orbitId, bad } = ctx;
  const [connectors, setConnectors] = useState<Connector[] | null>(null);
  useEffect(() => {
    api.connectors(orbitId).then(setConnectors, () => setConnectors([]));
  }, [orbitId]);
  const conn = connectors?.find((c) => c.id === d.connector);
  const tool = conn?.tools.find((t) => t.name === d.tool);
  const args = arr<Named>(d.arguments);
  const props = (tool?.schema?.properties ?? {}) as Record<string, { description?: string }>;
  const required = new Set((tool?.schema?.required as string[] | undefined) ?? []);
  return (
    <>
      {connectors && connectors.length === 0 && <p className="muted">{ft.noConnectors}</p>}
      <label className="field">
        <span className="field-label">{ft.connector}</span>
        <select value={str(d.connector)} aria-invalid={bad("connector") || undefined} onChange={(e) => set({ connector: e.target.value, tool: "", arguments: [] })}>
          <option value="">—</option>
          {connectors?.map((c) => (
            <option key={c.id} value={c.id}>
              {c.name}
            </option>
          ))}
        </select>
      </label>
      {conn && (
        <label className="field">
          <span className="field-label">{ft.tool}</span>
          <select
            value={str(d.tool)}
            aria-invalid={bad("tool") || undefined}
            onChange={(e) => {
              const t = conn.tools.find((x) => x.name === e.target.value);
              const names = Object.keys((t?.schema?.properties ?? {}) as object);
              set({ tool: e.target.value, arguments: names.map((name) => ({ name, value: args.find((a) => a.name === name)?.value ?? "" })) });
            }}
          >
            <option value="">—</option>
            {conn.tools
              .filter((t) => !t.off)
              .map((t) => (
                <option key={t.name} value={t.name}>
                  {t.title || t.name}
                </option>
              ))}
          </select>
          {tool && <span className="field-hint">{tool.description}</span>}
        </label>
      )}
      {tool && (
        <Section title={ft.arguments}>
          {args.map((a, i) => (
            <RefField
              key={a.name}
              label={`${a.name}${required.has(a.name) ? " *" : ""}`}
              hint={props[a.name]?.description}
              value={a.value}
              single
              onChange={(v) => set({ arguments: args.map((x, j) => (j === i ? { ...x, value: v } : x)) })}
            />
          ))}
        </Section>
      )}
    </>
  );
}

function Params({ d, set, ft }: { d: D; set: (p: D) => void; ft: FlowText }) {
  const p = (d.params ?? {}) as { temperature?: number; max_tokens?: number };
  return (
    <div className="field-pair">
      <label className="field">
        <span className="field-label">{ft.temperature}</span>
        <input
          type="number"
          min={0}
          max={2}
          step={0.1}
          value={p.temperature ?? ""}
          placeholder="—"
          onChange={(e) => set({ params: { ...p, temperature: e.target.value === "" ? undefined : Number(e.target.value) } })}
        />
      </label>
      <label className="field">
        <span className="field-label">{ft.maxTokens}</span>
        <input
          type="number"
          min={1}
          max={64000}
          value={p.max_tokens ?? ""}
          placeholder="—"
          onChange={(e) => set({ params: { ...p, max_tokens: e.target.value === "" ? undefined : Number(e.target.value) } })}
        />
      </label>
    </div>
  );
}

function ErrorPolicy({ node, onChange, ft }: { node: FlowNode; onChange: (n: FlowNode) => void; ft: FlowText }) {
  const strategy = node.on_error?.strategy ?? "fail";
  const [defaults, setDefaults] = useState(JSON.stringify(node.on_error?.default_outputs ?? {}, null, 2));
  const [badJson, setBadJson] = useState(false);
  return (
    <section className="panel-section">
      <h3>{ft.onError}</h3>
      <select
        aria-label={ft.onError}
        value={strategy}
        onChange={(e) => {
          const s = e.target.value as "fail" | "default" | "branch";
          onChange({ ...node, on_error: s === "fail" ? undefined : { strategy: s, default_outputs: node.on_error?.default_outputs } });
        }}
      >
        <option value="fail">{ft.onErrorFail}</option>
        <option value="default">{ft.onErrorDefault}</option>
        <option value="branch">{ft.onErrorBranch}</option>
      </select>
      {strategy === "default" && (
        <label className="field">
          <span className="field-label">{ft.defaults}</span>
          <textarea
            className="code-area"
            rows={3}
            value={defaults}
            aria-invalid={badJson || undefined}
            onChange={(e) => {
              setDefaults(e.target.value);
              try {
                const v = JSON.parse(e.target.value || "{}");
                setBadJson(false);
                onChange({ ...node, on_error: { strategy: "default", default_outputs: v } });
              } catch {
                setBadJson(true);
              }
            }}
          />
        </label>
      )}
      <div className="field-pair">
        <NumberField
          label={ft.retryMax}
          value={node.retry?.max ?? 0}
          min={0}
          max={5}
          onChange={(max) => onChange({ ...node, retry: max > 0 ? { max, interval_ms: node.retry?.interval_ms ?? 1000 } : undefined })}
        />
        {(node.retry?.max ?? 0) > 0 && (
          <NumberField
            label={ft.retryInterval}
            value={node.retry?.interval_ms ?? 1000}
            min={100}
            max={60000}
            step={100}
            onChange={(interval_ms) => onChange({ ...node, retry: { max: node.retry?.max ?? 1, interval_ms } })}
          />
        )}
      </div>
    </section>
  );
}

function NumberField(props: { label: string; value: number; min: number; max: number; step?: number; onChange: (v: number) => void }) {
  const { label, value, min, max, step = 1, onChange } = props;
  return (
    <label className="field">
      <span className="field-label">{label}</span>
      <input
        type="number"
        min={min}
        max={max}
        step={step}
        value={value}
        onChange={(e) => {
          const v = Number(e.target.value);
          if (Number.isFinite(v)) onChange(Math.min(max, Math.max(min, v)));
        }}
      />
    </label>
  );
}

function Segmented(props: { label: string; value: string; options: [string, string][]; onChange: (v: string) => void }) {
  return (
    <div className="field">
      <span className="field-label">{props.label}</span>
      <div className="segmented" role="radiogroup" aria-label={props.label}>
        {props.options.map(([v, l]) => (
          <button key={v} type="button" role="radio" aria-checked={props.value === v} onClick={() => props.onChange(v)}>
            {l}
          </button>
        ))}
      </div>
    </div>
  );
}

function AddButton({ ft, onClick }: { ft: FlowText; onClick: () => void }) {
  return (
    <button type="button" className="btn-text add-row" onClick={onClick}>
      + {ft.add}
    </button>
  );
}

function RemoveButton({ ft, onClick }: { ft: FlowText; onClick: () => void }) {
  return (
    <button type="button" className="btn-icon remove-row" aria-label={ft.remove} title={ft.remove} onClick={onClick}>
      ×
    </button>
  );
}
