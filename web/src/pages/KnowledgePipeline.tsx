import { useCallback, useEffect, useRef, useState } from "react";
import {
  ApiError,
  api,
  currentToken,
  readResponse,
  refresh,
  request,
  type Library,
  type LibraryDocument,
  type Orbit,
  type Provider,
} from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { ModelPicker } from "./ModelPicker";
import {
  MAX_META,
  MAX_RULES,
  canMove,
  forServer,
  isToggleable,
  moveStep,
  sameSteps,
  setStep,
  tidy,
  validate,
  type LLMStep,
  type Pipeline,
  type PipelinePreview,
  type PipelineStep,
  type SplitStep,
} from "./knowledgePipelineModel";
import { useKnowledgePipelineText, type KnowledgePipelineText } from "./knowledgePipelineStrings";
import "./knowledge.css";

// --- api ---

const pipeBase = (orbitId: string, libraryId: string) => `/api/v1/orbits/${orbitId}/libraries/${libraryId}/pipeline`;

const pipelineApi = {
  get: (o: string, l: string) => request<Pipeline>("GET", pipeBase(o, l)),
  save: (o: string, l: string, steps: PipelineStep[]) => request<Pipeline>("PUT", pipeBase(o, l), { steps }),
  reprocess: (o: string, l: string) => request<{ queued: number }>("POST", `${pipeBase(o, l)}/reprocess`, {}),
  previewDocument: (o: string, l: string, documentId: string, steps: PipelineStep[]) =>
    request<PipelinePreview>("POST", `${pipeBase(o, l)}/preview`, { document_id: documentId, steps }),
  /** The sample goes up as a multipart form: the pipeline first, then the file. */
  async previewFile(o: string, l: string, file: File, steps: PipelineStep[]): Promise<PipelinePreview> {
    const send = () => {
      const form = new FormData();
      form.append("steps", JSON.stringify(steps));
      form.append("file", file, file.name);
      const token = currentToken();
      return fetch(`${pipeBase(o, l)}/preview`, {
        method: "POST",
        headers: token ? { Authorization: `Bearer ${token}` } : {},
        body: form,
        credentials: "same-origin",
      });
    };
    let res = await send();
    if (res.status === 401 && currentToken() !== null && (await refresh())) res = await send();
    return readResponse<PipelinePreview>(res);
  },
};

function useErrorText() {
  const st = useKnowledgePipelineText();
  const { t } = useI18n();
  return (e: unknown): string => {
    if (e instanceof ApiError && st.errors[e.code]) return st.errors[e.code];
    return errorText(t, e);
  };
}

// --- the section ---

/**
 * KnowledgePipeline shows the steps that turn a file into indexed passages as
 * a vertical list of cards, with a preview of the result. Editors change and
 * save it and reprocess the documents; viewers read.
 */
export function KnowledgePipeline(props: { orbit: Orbit; library: Library; onChanged?: () => void }) {
  const { orbit, library, onChanged } = props;
  const st = useKnowledgePipelineText();
  const errText = useErrorText();
  const canEdit = orbit.role !== "viewer";
  const external = library.kind === "external";
  const [saved, setSaved] = useState<Pipeline | null>(null);
  const [draft, setDraft] = useState<PipelineStep[]>([]);
  const [providers, setProviders] = useState<Provider[]>([]);
  const [busy, setBusy] = useState<"save" | "reprocess" | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const changed = useRef(onChanged);
  changed.current = onChanged;

  const load = useCallback(async () => {
    try {
      const p = await pipelineApi.get(orbit.id, library.id);
      setSaved(p);
      setDraft(p.steps);
      setError(null);
    } catch (e) {
      setError(errText(e));
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id, library.id]);

  useEffect(() => {
    if (external) return;
    void load();
    api.providers(orbit.id).then(setProviders, () => undefined);
  }, [orbit.id, library.id, external, load]);

  if (external) {
    return (
      <section className="kp">
        <h3 className="kp-title">{st.title}</h3>
        <p className="nudge-text">{st.external}</p>
      </section>
    );
  }
  if (!saved) {
    return (
      <section className="kp">
        <h3 className="kp-title">{st.title}</h3>
        {error ? <p className="form-error" role="alert">{error}</p> : <p className="muted">{st.loading}</p>}
      </section>
    );
  }

  const problems = validate(draft);
  const dirty = !sameSteps(draft, saved.steps);
  const patch = (i: number, p: Partial<PipelineStep>) => setDraft((d) => setStep(d, i, p));

  async function save() {
    setBusy("save");
    setError(null);
    setNotice(null);
    try {
      const p = await pipelineApi.save(orbit.id, library.id, forServer(tidy(draft)));
      setSaved(p);
      setDraft(p.steps);
      setNotice(st.saved);
      changed.current?.();
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(null);
    }
  }

  async function reprocess() {
    if (!window.confirm(st.reprocessConfirm)) return;
    setBusy("reprocess");
    setError(null);
    setNotice(null);
    try {
      const r = await pipelineApi.reprocess(orbit.id, library.id);
      setNotice(st.reprocessed(r.queued));
      changed.current?.();
      await load();
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(null);
    }
  }

  return (
    <section className="kp">
      <header className="kp-head">
        <div>
          <h3 className="kp-title">{st.title}</h3>
          <p className="field-hint">{st.lead}</p>
        </div>
        <span className="kp-version" data-default={saved.default}>
          {st.version(saved.version)}
        </span>
      </header>
      {saved.default && <p className="nudge-text">{st.defaultNote}</p>}
      {!canEdit && <p className="field-hint">{st.readOnly}</p>}

      <fieldset className="kp-fieldset" disabled={!canEdit}>
        <ol className="kp-steps">
          {draft.map((s, i) => (
            <StepCard
              key={s.type}
              index={i}
              step={s}
              steps={draft}
              st={st}
              orbitId={orbit.id}
              providers={providers}
              problems={problems.filter((p) => p.step === s.type).map((p) => st.problems[p.code])}
              onPatch={(p) => patch(i, p)}
              onMove={(dir) => setDraft((d) => moveStep(d, i, dir))}
            />
          ))}
        </ol>
      </fieldset>

      {canEdit && (
        <div className="kp-actions">
          <button className="btn btn-primary" disabled={!dirty || problems.length > 0 || busy !== null} onClick={save}>
            {busy === "save" ? st.saving : st.save}
          </button>
          {dirty && (
            <button className="btn-text" disabled={busy !== null} onClick={() => setDraft(saved.steps)}>
              {st.discard}
            </button>
          )}
          <button
            className="btn btn-quiet"
            disabled={dirty || busy !== null}
            title={dirty ? st.unsavedFirst : undefined}
            onClick={reprocess}
          >
            {busy === "reprocess" ? st.reprocessing : st.reprocess}
          </button>
          <span className="field-hint kp-status">
            {dirty ? st.unsaved : saved.outdated > 0 ? st.outdated(saved.outdated) : st.allCurrent}
          </span>
        </div>
      )}
      {notice && (
        <p className="kp-notice" role="status">
          {notice}
        </p>
      )}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}

      <PreviewPanel orbit={orbit} library={library} steps={draft} blocked={problems.length > 0} />
    </section>
  );
}

// --- one step ---

function StepCard(props: {
  index: number;
  step: PipelineStep;
  steps: PipelineStep[];
  st: KnowledgePipelineText;
  orbitId: string;
  providers: Provider[];
  problems: string[];
  onPatch: (p: Partial<PipelineStep>) => void;
  onMove: (dir: -1 | 1) => void;
}) {
  const { index, step, steps, st, orbitId, providers, problems, onPatch, onMove } = props;
  const info = st.steps[step.type];
  const toggle = isToggleable(step.type);
  const titleId = `kp-step-${step.type}`;
  return (
    <li className="kp-step" data-type={step.type} data-off={!step.enabled}>
      <div className="kp-step-head">
        <span className="kp-step-num" aria-hidden="true">
          {index + 1}
        </span>
        <div className="kp-step-text">
          <strong id={titleId}>{info.title}</strong>
          <span className="field-hint">{info.text}</span>
        </div>
        <div className="kp-step-tools">
          {(canMove(steps, index, -1) || canMove(steps, index, 1)) && (
            <>
              <button type="button" className="btn-icon" disabled={!canMove(steps, index, -1)} aria-label={st.moveUp} title={st.moveUp} onClick={() => onMove(-1)}>
                ↑
              </button>
              <button type="button" className="btn-icon" disabled={!canMove(steps, index, 1)} aria-label={st.moveDown} title={st.moveDown} onClick={() => onMove(1)}>
                ↓
              </button>
            </>
          )}
          {toggle && (
            <button
              type="button"
              role="switch"
              aria-checked={step.enabled}
              aria-labelledby={titleId}
              className="switch"
              onClick={() => onPatch({ enabled: !step.enabled })}
            >
              <span className="switch-knob" />
            </button>
          )}
        </div>
      </div>
      {step.enabled && (
        <div className="kp-step-body">
          {step.type === "extract" && <p className="field-hint">{st.extractDone}</p>}
          {step.type === "clean" && step.clean && <CleanBody st={st} step={step} onPatch={onPatch} />}
          {step.type === "split" && step.split && (
            <SplitBody st={st} value={step.split} onChange={(split) => onPatch({ split })} />
          )}
          {step.type === "llm" && step.llm && (
            <LLMBody st={st} orbitId={orbitId} providers={providers} value={step.llm} onChange={(llm) => onPatch({ llm })} />
          )}
          {step.type === "metadata" && <MetaBody st={st} pairs={step.metadata ?? []} onChange={(metadata) => onPatch({ metadata })} />}
          {step.type === "embed" && (
            <p className="field-hint">{step.info?.model ? st.embedModel(step.info.model) : st.embedNone}</p>
          )}
          {problems.map((p) => (
            <p key={p} className="form-error" role="alert">
              {p}
            </p>
          ))}
        </div>
      )}
    </li>
  );
}

function CleanBody(props: { st: KnowledgePipelineText; step: PipelineStep; onPatch: (p: Partial<PipelineStep>) => void }) {
  const { st, step, onPatch } = props;
  const c = step.clean!;
  const set = (p: Partial<typeof c>) => onPatch({ clean: { ...c, ...p } });
  const setRule = (i: number, p: Partial<(typeof c.rules)[number]>) =>
    set({ rules: c.rules.map((r, k) => (k === i ? { ...r, ...p } : r)) });
  return (
    <div className="kp-body">
      <label className="check">
        <input type="checkbox" checked={c.strip_whitespace} onChange={(e) => set({ strip_whitespace: e.target.checked })} />
        {st.stripWhitespace}
      </label>
      <label className="check">
        <input type="checkbox" checked={c.strip_urls} onChange={(e) => set({ strip_urls: e.target.checked })} />
        {st.stripUrls}
      </label>
      <label className="check">
        <input type="checkbox" checked={c.strip_emails} onChange={(e) => set({ strip_emails: e.target.checked })} />
        {st.stripEmails}
      </label>
      <div className="field">
        <span className="field-label">{st.rules}</span>
        <span className="field-hint">{st.rulesHint}</span>
        {c.rules.map((r, i) => (
          <div className="kp-row" key={i}>
            <input
              type="text"
              spellCheck={false}
              aria-label={st.rulePattern}
              placeholder={st.rulePattern}
              value={r.pattern}
              maxLength={200}
              onChange={(e) => setRule(i, { pattern: e.target.value })}
            />
            <input
              type="text"
              spellCheck={false}
              aria-label={st.ruleReplace}
              placeholder={st.ruleReplace}
              value={r.replace}
              maxLength={200}
              onChange={(e) => setRule(i, { replace: e.target.value })}
            />
            <button type="button" className="btn-icon" aria-label={st.removeRule} title={st.removeRule} onClick={() => set({ rules: c.rules.filter((_, k) => k !== i) })}>
              ×
            </button>
          </div>
        ))}
        {c.rules.length < MAX_RULES && (
          <button type="button" className="btn-text kp-add" onClick={() => set({ rules: [...c.rules, { pattern: "", replace: "" }] })}>
            + {st.addRule}
          </button>
        )}
      </div>
    </div>
  );
}

function SplitBody(props: { st: KnowledgePipelineText; value: SplitStep; onChange: (s: SplitStep) => void }) {
  const { st, value, onChange } = props;
  const set = (p: Partial<SplitStep>) => onChange({ ...value, ...p });
  const parent = value.parent;
  const setParent = (p: Partial<SplitStep["parent"]>) => onChange({ ...value, parent: { ...parent, ...p } });
  const num = (fn: (n: number) => void) => (e: { target: { value: string } }) => fn(Number(e.target.value));
  return (
    <div className="kp-body">
      <div className="field">
        <span className="field-label">{st.mode}</span>
        <div className="segmented" role="radiogroup" aria-label={st.mode}>
          {(["general", "parent_child"] as const).map((md) => (
            <button
              key={md}
              type="button"
              role="radio"
              aria-checked={value.mode === md}
              onClick={() =>
                set(md === "parent_child" ? { mode: md, max_tokens: Math.min(value.max_tokens, 200), overlap: Math.min(value.overlap, 100) } : { mode: md })
              }
            >
              {st.modes[md]}
            </button>
          ))}
        </div>
        <span className="field-hint">{st.modeHint[value.mode]}</span>
      </div>
      <div className="field-pair">
        <label className="field">
          <span className="field-label">{st.maxTokens}</span>
          <input type="number" min={50} max={2000} value={value.max_tokens} onChange={num((n) => set({ max_tokens: n }))} />
        </label>
        <label className="field">
          <span className="field-label">{st.overlap}</span>
          <input type="number" min={0} max={1000} value={value.overlap} onChange={num((n) => set({ overlap: n }))} />
        </label>
      </div>
      <label className="field">
        <span className="field-label">{st.separator}</span>
        <input type="text" spellCheck={false} maxLength={20} value={value.separator} onChange={(e) => set({ separator: e.target.value })} />
        <span className="field-hint">{st.separatorHint}</span>
      </label>
      {value.mode === "parent_child" && (
        <div className="kp-group">
          <div className="field">
            <span className="field-label">{st.parentBy}</span>
            <div className="segmented" role="radiogroup" aria-label={st.parentBy}>
              {(["paragraph", "whole"] as const).map((by) => (
                <button key={by} type="button" role="radio" aria-checked={parent.by === by} onClick={() => setParent({ by })}>
                  {st.parentByOpts[by]}
                </button>
              ))}
            </div>
          </div>
          <div className="field-pair">
            <label className="field">
              <span className="field-label">{st.parentMax}</span>
              <input type="number" min={300} max={4000} value={parent.max_tokens} onChange={num((n) => setParent({ max_tokens: n }))} />
            </label>
            <label className="field">
              <span className="field-label">{st.parentSeparator}</span>
              <input type="text" spellCheck={false} maxLength={20} value={parent.separator} onChange={(e) => setParent({ separator: e.target.value })} />
            </label>
          </div>
        </div>
      )}
    </div>
  );
}

function LLMBody(props: {
  st: KnowledgePipelineText;
  orbitId: string;
  providers: Provider[];
  value: LLMStep;
  onChange: (v: LLMStep) => void;
}) {
  const { st, orbitId, providers, value, onChange } = props;
  const set = (p: Partial<LLMStep>) => onChange({ ...value, ...p });
  return (
    <div className="kp-body">
      <div className="field">
        <span className="field-label">{st.task}</span>
        <div className="segmented" role="radiogroup" aria-label={st.task}>
          {(["summary", "qa"] as const).map((task) => (
            <button key={task} type="button" role="radio" aria-checked={value.task === task} onClick={() => set({ task })}>
              {st.tasks[task]}
            </button>
          ))}
        </div>
        <span className="field-hint">{st.taskHint[value.task]}</span>
      </div>
      <ModelPicker
        orbitId={orbitId}
        providers={providers}
        credentialId={value.credential_id}
        model={value.model}
        onChange={(credential_id, model) => set({ credential_id, model })}
      />
      <div className="field-pair">
        <label className="field">
          <span className="field-label">{st.language}</span>
          <select value={value.language} onChange={(e) => set({ language: e.target.value as LLMStep["language"] })}>
            {(["auto", "ru", "en"] as const).map((l) => (
              <option key={l} value={l}>
                {st.languages[l]}
              </option>
            ))}
          </select>
        </label>
        {value.task === "qa" && (
          <label className="field">
            <span className="field-label">{st.perChunk}</span>
            <input type="number" min={1} max={10} value={value.per_chunk} onChange={(e) => set({ per_chunk: Number(e.target.value) })} />
          </label>
        )}
      </div>
      <p className="nudge-text">{st.modelCost}</p>
    </div>
  );
}

function MetaBody(props: { st: KnowledgePipelineText; pairs: { key: string; value: string }[]; onChange: (p: { key: string; value: string }[]) => void }) {
  const { st, pairs, onChange } = props;
  const setPair = (i: number, p: Partial<(typeof pairs)[number]>) => onChange(pairs.map((x, k) => (k === i ? { ...x, ...p } : x)));
  return (
    <div className="kp-body">
      {pairs.map((p, i) => (
        <div className="kp-row" key={i}>
          <input
            type="text"
            spellCheck={false}
            aria-label={st.metaKey}
            placeholder={st.metaKey}
            value={p.key}
            maxLength={40}
            onChange={(e) => setPair(i, { key: e.target.value })}
          />
          <input
            type="text"
            aria-label={st.metaValue}
            placeholder={st.metaValue}
            value={p.value}
            maxLength={500}
            onChange={(e) => setPair(i, { value: e.target.value })}
          />
          <button type="button" className="btn-icon" aria-label={st.removeMeta} title={st.removeMeta} onClick={() => onChange(pairs.filter((_, k) => k !== i))}>
            ×
          </button>
        </div>
      ))}
      {pairs.length < MAX_META && (
        <button type="button" className="btn-text kp-add" onClick={() => onChange([...pairs, { key: "", value: "" }])}>
          + {st.addMeta}
        </button>
      )}
      <span className="field-hint">{st.metaHint}</span>
    </div>
  );
}

// --- preview ---

function PreviewPanel(props: { orbit: Orbit; library: Library; steps: PipelineStep[]; blocked: boolean }) {
  const { orbit, library, steps, blocked } = props;
  const st = useKnowledgePipelineText();
  const errText = useErrorText();
  const [file, setFile] = useState<File | null>(null);
  const [docId, setDocId] = useState("");
  const [docs, setDocs] = useState<LibraryDocument[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<PipelinePreview | null>(null);
  const input = useRef<HTMLInputElement>(null);

  useEffect(() => {
    api.documents(orbit.id, library.id).then(
      (d) => setDocs(d.filter((x) => x.status === "ready")),
      () => undefined,
    );
  }, [orbit.id, library.id]);

  async function run() {
    if (!file && !docId) {
      setError(st.chooseSample);
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const body = forServer(tidy(steps));
      setResult(
        file
          ? await pipelineApi.previewFile(orbit.id, library.id, file, body)
          : await pipelineApi.previewDocument(orbit.id, library.id, docId, body),
      );
    } catch (e) {
      setResult(null);
      setError(errText(e));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="kp-preview">
      <h4 className="kp-subtitle">{st.preview}</h4>
      <p className="field-hint">{st.previewLead}</p>
      <div className="kp-sample">
        <label className="field">
          <span className="field-label">{st.sampleFile}</span>
          <input
            ref={input}
            type="file"
            onChange={(e) => {
              setFile(e.target.files?.[0] ?? null);
              if (e.target.files?.[0]) setDocId("");
            }}
          />
        </label>
        <label className="field">
          <span className="field-label">{st.orDocument}</span>
          <select
            value={docId}
            onChange={(e) => {
              setDocId(e.target.value);
              if (e.target.value) {
                setFile(null);
                if (input.current) input.current.value = "";
              }
            }}
          >
            <option value="">{st.noDocument}</option>
            {docs.map((d) => (
              <option key={d.id} value={d.id}>
                {d.name}
              </option>
            ))}
          </select>
        </label>
        <button className="btn btn-quiet" disabled={busy || blocked} onClick={run}>
          {busy ? st.running : st.run}
        </button>
      </div>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {result && <PreviewResult st={st} result={result} />}
    </div>
  );
}

function PreviewResult({ st, result }: { st: KnowledgePipelineText; result: PipelinePreview }) {
  return (
    <div className="kp-result">
      <ul className="kp-stats">
        {result.steps.map((s) => (
          <li key={s.type} data-off={!s.enabled}>
            <span>{st.steps[s.type].title}</span>
            <span className="muted">{s.enabled || s.type === "extract" ? `${s.out} ${st.statsOut[s.type]}` : st.skipped}</span>
          </li>
        ))}
      </ul>
      <p className="field-hint">{st.total(result.total, result.chunks.length)}</p>
      {result.model_limited && <p className="nudge-text">{st.modelLimited(5)}</p>}
      <ol className="passage-list">
        {result.chunks.map((c, i) => (
          <li className="passage" key={i}>
            <div className="passage-head">
              <span className="muted">
                #{i + 1}
                {c.page > 0 ? ` · ${st.page(c.page)}` : ""} · {st.tokens(c.tokens)}
              </span>
            </div>
            <p className="passage-text">{c.content}</p>
            {c.metadata && Object.keys(c.metadata).length > 0 && (
              <dl className="kp-meta">
                {Object.entries(c.metadata).map(([k, v]) => (
                  <div key={k}>
                    <dt>{k}</dt>
                    <dd>{String(v)}</dd>
                  </div>
                ))}
              </dl>
            )}
            {c.parent && (
              <details className="preview-children">
                <summary>{st.parentText}</summary>
                <p className="passage-text">{c.parent}</p>
              </details>
            )}
          </li>
        ))}
      </ol>
    </div>
  );
}
