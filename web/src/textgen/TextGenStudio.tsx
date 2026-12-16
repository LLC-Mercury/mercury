import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { ApiError, api, type Assistant, type Orbit, type Provider } from "../api";
import { VarEditor } from "../components/VarEditor";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { AccessPoint } from "../launch/AccessPoint";
import { AppLogsPage, AppMetricsPage } from "../launch/AppInsights";
import { launchApi } from "../launch/client";
import { KnowledgePicker } from "../pages/KnowledgePicker";
import { ModelPicker } from "../pages/ModelPicker";
import { Link, navigate, useTitle } from "../router";
import { NotFound } from "../router/NotFound";
import "../agents/agents.css";
import { BatchRunner } from "./BatchRunner";
import { CompletionRunner } from "./CompletionRunner";
import { consoleBatchClient, textGenApi, textGenPath, type TextGenApp, type TextGenConfig } from "./textGenApi";
import { addVariable, mainVariable, specsOf } from "./textGenForm";
import { useTextGenText } from "./textGenStrings";
import "./textgen.css";

type SaveState = { kind: "idle" } | { kind: "saving" } | { kind: "saved" } | { kind: "error"; text: string; field?: string };
type View = "configure" | "access" | "logs" | "monitoring";
type Draft = { name: string; config: TextGenConfig };

/**
 * One text generator: Configure (the prompt template, the form, the model and
 * knowledge on the left, a live try-it pane on the right), Access point, Logs
 * and Monitoring. `view` is the URL section after the id (absent: configure).
 * The draft saves itself; Publish makes it live.
 */
export function TextGenStudio(props: {
  orbit: Orbit;
  appId: string;
  providers: Provider[];
  view?: string;
  /** The orbit as logs and monitoring may see it; absent when the role has no access to them. */
  insights?: Orbit;
  onClose: () => void;
  /** Hide the built-in section tabs when the shell shows the sections itself. */
  hideTabs?: boolean;
}) {
  const { orbit, appId, providers, insights, onClose, hideTabs } = props;
  const { t } = useI18n();
  const x = useTextGenText();
  const [app, setApp] = useState<TextGenApp | null>(null);
  const [draft, setDraft] = useState<Draft | null>(null);
  const [save, setSave] = useState<SaveState>({ kind: "idle" });
  const [loadError, setLoadError] = useState<string | null>(null);
  const [publishing, setPublishing] = useState(false);
  const [newField, setNewField] = useState("");
  const [fieldProblem, setFieldProblem] = useState<string | null>(null);
  const [tryTab, setTryTab] = useState<"one" | "batch">("one");
  const canEdit = orbit.role !== "viewer";
  const pane: View = props.view === "access" || props.view === "site" ? "access" : props.view === "logs" ? "logs" : props.view === "monitoring" ? "monitoring" : "configure";

  const dirty = useRef(false);
  const timer = useRef<number | undefined>(undefined);
  const inflight = useRef<Promise<void> | null>(null);
  const draftRef = useRef<Draft | null>(null);
  draftRef.current = draft;

  const adopt = (a: TextGenApp) => {
    setApp(a);
    setDraft({ name: a.name, config: { ...a.config, params: a.config.params ?? {} } });
  };
  useEffect(() => {
    textGenApi.get(orbit.id, appId).then(
      (a) => {
        if (a.config.kind !== "completion") {
          // Another kind of app opens in its own studio.
          navigate(a.config.kind === ("agent" as string) ? `/o/${orbit.id}/agents/${appId}` : `/o/${orbit.id}/assistants/${appId}`, { replace: true });
          return;
        }
        adopt(a);
      },
      (e) => setLoadError(errorText(t, e)),
    );
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id, appId]);

  const flush = useCallback(async () => {
    window.clearTimeout(timer.current);
    if (inflight.current) await inflight.current;
    if (!dirty.current || !draftRef.current) return;
    dirty.current = false;
    const d = draftRef.current;
    setSave({ kind: "saving" });
    inflight.current = textGenApi
      .update(orbit.id, appId, d.name, d.config)
      .then(
        (a) => {
          setApp(a);
          setSave(dirty.current ? { kind: "saving" } : { kind: "saved" });
        },
        (e) => setSave({ kind: "error", text: errorText(t, e), field: e instanceof ApiError ? e.field : undefined }),
      )
      .finally(() => {
        inflight.current = null;
      });
    await inflight.current;
  }, [orbit.id, appId, t]);
  useEffect(() => () => void flush(), [flush]);

  const update = (fn: (d: Draft) => Draft) => {
    setDraft((d) => (d ? fn(d) : d));
    dirty.current = true;
    setSave({ kind: "saving" });
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => void flush(), 600);
  };
  const setConfig = (patch: Partial<TextGenConfig>) => update((d) => ({ ...d, config: { ...d.config, ...patch } }));
  const setProfile = (patch: Partial<NonNullable<TextGenConfig["profile"]>>) => setConfig({ profile: { ...draft?.config.profile, ...patch } });

  // The batch tab runs the draft: save what is typed before a batch starts.
  const batchClient = useMemo(() => {
    const base = consoleBatchClient(orbit.id, appId);
    return { ...base, startBatch: async (name: string, csv: string) => (await flush(), base.startBatch(name, csv)) };
  }, [orbit.id, appId, flush]);

  const tabs: { id: View; label: string }[] = [
    { id: "configure", label: x.secConfigure },
    { id: "access", label: x.secAccess },
    ...(insights
      ? ([
          { id: "logs", label: x.secLogs },
          { id: "monitoring", label: x.secMonitoring },
        ] as { id: View; label: string }[])
      : []),
  ];
  useTitle(draft?.name);

  if (loadError) {
    return (
      <main className="studio">
        <p className="form-error studio-load-error">
          {x.loadError}: {loadError}
        </p>
        <button className="btn btn-quiet" onClick={onClose}>
          {x.back}
        </button>
      </main>
    );
  }
  if (!app || !draft) return <main className="studio" aria-busy="true" />;

  const c = draft.config;
  const specs = specsOf(c.prompt, c.variables);
  const bad = (field: string) => (save.kind === "error" && save.field === field) || undefined;
  const ready = Boolean(c.credential_id && c.model);
  const live = Boolean(app.live) && !app.changed;
  const status = !app.live ? x.draft : app.changed ? x.unpublished : x.published(app.live.number);

  async function publish() {
    setPublishing(true);
    try {
      await flush();
      adopt((await api.publish(orbit.id, appId)) as unknown as TextGenApp);
    } catch (e) {
      setSave({ kind: "error", text: errorText(t, e) });
    } finally {
      setPublishing(false);
    }
  }

  const onAccessChange = (a: Assistant) => {
    const next = a as unknown as TextGenApp;
    if (next.updated_at !== app.updated_at) {
      window.clearTimeout(timer.current);
      dirty.current = false;
      adopt(next);
      navigate(textGenPath(orbit.id, appId));
    } else setApp(next);
  };

  function addField() {
    const r = addVariable(c.prompt, newField);
    if (r.problem) {
      setFieldProblem(r.problem === "invalid" ? x.fieldInvalid : r.problem === "exists" ? x.fieldExists : x.fieldFull);
      return;
    }
    setFieldProblem(null);
    setNewField("");
    setConfig({ prompt: r.prompt });
  }

  return (
    <main className="studio agent-studio textgen-studio">
      <header className="studio-head">
        <div className="agent-head-name">
          <Link className="btn-text agent-back" to={textGenPath(orbit.id)} onClick={() => void flush()}>
            ← {x.back}
          </Link>
          <span className="agent-icon" aria-hidden="true">
            {c.profile?.icon || "✍"}
          </span>
          <input
            className="studio-name"
            aria-label={x.name}
            value={draft.name}
            maxLength={80}
            readOnly={!canEdit}
            aria-invalid={bad("name")}
            onChange={(e) => update((d) => ({ ...d, name: e.target.value }))}
          />
        </div>
        <span className={`save-state save-${save.kind}`} role="status">
          {save.kind === "saving" ? x.saving : save.kind === "saved" ? x.saved : ""}
        </span>
        <div className="publish-box">
          <span className={`publish-status ${live ? "is-live" : ""}`}>
            <span className="publish-dot" aria-hidden="true" />
            {status}
          </span>
          {canEdit && (
            <button className="btn btn-primary" title={x.publishHint} disabled={publishing || !ready || !c.prompt.trim() || (live && save.kind !== "saving")} onClick={publish}>
              {publishing ? x.publishing : x.publish}
            </button>
          )}
        </div>
      </header>

      {!hideTabs && (
        <nav className="agent-tabs" aria-label={x.tabsLabel}>
          {tabs.map((tab) => (
            <Link key={tab.id} to={textGenPath(orbit.id, appId, tab.id === "configure" ? undefined : tab.id)} aria-current={pane === tab.id ? "page" : undefined} className="agent-tab">
              {tab.label}
            </Link>
          ))}
        </nav>
      )}

      {pane !== "configure" && (
        <div className="app-page">
          {(pane === "logs" || pane === "monitoring") && !insights ? (
            <NotFound what="tab" back={textGenPath(orbit.id, appId)} />
          ) : pane === "access" ? (
            <div className="agent-access">
              <AccessPoint orbit={orbit} canEdit={canEdit} kind="assistant" textGen assistant={app as unknown as Assistant} onAssistant={onAccessChange} />
            </div>
          ) : pane === "logs" && insights ? (
            <AppLogsPage orbit={insights} appId={app.id} />
          ) : insights ? (
            <AppMetricsPage orbit={insights} appId={app.id} />
          ) : null}
        </div>
      )}

      {/* Kept mounted while another section is open, so the results are not lost. */}
      <div className="studio-body" hidden={pane !== "configure"}>
        <section className="studio-config agent-config" aria-label={x.secConfigure}>
          {!canEdit && <p className="muted">{x.readOnly}</p>}
          {save.kind === "error" && (
            <p className="form-error" role="alert">
              {save.text}
            </p>
          )}
          <fieldset disabled={!canEdit} className="config-fields">
            <Section title={x.profile}>
              <div className="field-pair agent-profile">
                <label className="field">
                  <span className="field-label">{x.icon}</span>
                  <input value={c.profile?.icon ?? ""} maxLength={16} aria-invalid={bad("icon")} onChange={(e) => setProfile({ icon: e.target.value })} />
                  <span className="field-hint">{x.iconHint}</span>
                </label>
              </div>
              <label className="field">
                <span className="field-label">{x.description}</span>
                <textarea value={c.profile?.description ?? ""} rows={2} maxLength={1000} placeholder={x.descriptionPlaceholder} onChange={(e) => setProfile({ description: e.target.value })} />
              </label>
            </Section>

            <Section title={x.secPrompt} open>
              <label className="field">
                <span className="field-label">{x.prompt}</span>
                <textarea
                  className="prompt-input"
                  value={c.prompt}
                  rows={10}
                  maxLength={20000}
                  aria-invalid={bad("prompt")}
                  placeholder={x.promptPlaceholder}
                  onChange={(e) => setConfig({ prompt: e.target.value })}
                />
                <span className="field-hint">{x.promptHint}</span>
              </label>
            </Section>

            <Section title={x.secForm} open count={specs.length}>
              <p className="field-hint textgen-form-lead">{x.formLead}</p>
              <div className="textgen-add">
                <label className="field">
                  <span className="field-label">{x.addField}</span>
                  <input
                    value={newField}
                    maxLength={40}
                    placeholder={x.addFieldPlaceholder}
                    aria-invalid={fieldProblem ? true : undefined}
                    onChange={(e) => {
                      setNewField(e.target.value);
                      setFieldProblem(null);
                    }}
                    onKeyDown={(e) => {
                      if (e.key === "Enter") {
                        e.preventDefault();
                        addField();
                      }
                    }}
                  />
                </label>
                <button type="button" className="btn btn-quiet" onClick={addField} disabled={!newField.trim()}>
                  {x.addFieldButton}
                </button>
              </div>
              {fieldProblem && (
                <p className="form-error" role="alert">
                  {fieldProblem}
                </p>
              )}
              {specs.length === 0 ? <p className="muted">{x.noFields}</p> : <VarEditor prompt={c.prompt} value={c.variables} disabled={!canEdit} onChange={(variables) => setConfig({ variables })} />}
            </Section>

            <Section title={x.secModel} open>
              <ModelPicker orbitId={orbit.id} providers={providers} credentialId={c.credential_id} model={c.model} onChange={(credential_id, model) => setConfig({ credential_id, model })} />
              <div className="fallback-block">
                <span className="field-label">{x.fallbackModel}</span>
                <span className="field-hint">{x.fallbackHint}</span>
                <ModelPicker
                  orbitId={orbit.id}
                  providers={providers}
                  credentialId={c.fallback_credential_id ?? ""}
                  model={c.fallback_model ?? ""}
                  onChange={(fallback_credential_id, fallback_model) => setConfig({ fallback_credential_id, fallback_model })}
                />
              </div>
              <div className="field">
                <span className="field-label" id="tg-temp">
                  {x.creativity}: <strong>{c.params.temperature ?? x.providerDefault}</strong>
                </span>
                <div className="range-row">
                  <input
                    type="range"
                    min={0}
                    max={2}
                    step={0.1}
                    aria-labelledby="tg-temp"
                    value={c.params.temperature ?? 1}
                    onChange={(e) => setConfig({ params: { ...c.params, temperature: Number(e.target.value) } })}
                  />
                  {c.params.temperature !== undefined && (
                    <button type="button" className="btn-text" onClick={() => setConfig({ params: { ...c.params, temperature: undefined } })}>
                      {x.providerDefault}
                    </button>
                  )}
                </div>
              </div>
              <label className="field steps-field">
                <span className="field-label">{x.maxAnswer}</span>
                <input
                  type="number"
                  min={0}
                  max={200000}
                  step={256}
                  value={c.params.max_tokens ?? 0}
                  aria-invalid={bad("max_tokens")}
                  onChange={(e) => setConfig({ params: { ...c.params, max_tokens: Math.max(0, Number(e.target.value) || 0) } })}
                />
                <span className="field-hint">{x.maxAnswerHint}</span>
              </label>
            </Section>

            <Section title={x.secKnowledge} count={c.knowledge?.libraries?.length}>
              <span className="field-hint">{x.knowledgeHint}</span>
              <KnowledgePicker orbitId={orbit.id} value={c.knowledge} onChange={(knowledge) => setConfig({ knowledge: { ...knowledge, as_tool: false } })} />
              {(c.knowledge?.libraries?.length ?? 0) > 0 && specs.length > 0 && (
                <label className="field">
                  <span className="field-label">{x.mainField}</span>
                  <select
                    value={c.completion?.main_variable ?? ""}
                    aria-invalid={bad("completion.main_variable")}
                    onChange={(e) => setConfig({ completion: { main_variable: e.target.value || undefined } })}
                  >
                    <option value="">
                      {x.mainFieldAuto} ({mainVariable(specs)})
                    </option>
                    {specs.map((s) => (
                      <option key={s.name} value={s.name}>
                        {s.label || s.name}
                      </option>
                    ))}
                  </select>
                </label>
              )}
            </Section>
          </fieldset>

          {canEdit && (
            <button
              className="btn-text danger-text"
              onClick={async () => {
                if (!window.confirm(x.confirmDelete)) return;
                window.clearTimeout(timer.current);
                dirty.current = false;
                try {
                  await api.deleteAssistant(orbit.id, appId);
                  onClose();
                } catch (e) {
                  setSave({ kind: "error", text: errorText(t, e) });
                }
              }}
            >
              {x.deleteApp}
            </button>
          )}
        </section>

        <section className="studio-chat textgen-preview" aria-label={x.preview}>
          <h2 className="textgen-preview-title">{x.preview}</h2>
          {canEdit && (
            <div className="tabs textgen-try-tabs" role="tablist" aria-label={x.preview}>
              {(["one", "batch"] as const).map((id) => (
                <button key={id} role="tab" aria-selected={tryTab === id} onClick={() => setTryTab(id)}>
                  {id === "one" ? x.one : x.batch}
                </button>
              ))}
            </div>
          )}
          {/* Both stay mounted, so a run or a batch in progress is not lost by switching. */}
          <div hidden={tryTab !== "one" && canEdit}>
            <p className="field-hint">{x.previewHint}</p>
            {specs.length === 0 && <p className="field-hint">{x.noFieldsToRun}</p>}
            <CompletionRunner
              specs={specs}
              run={textGenApi.run(orbit.id, appId)}
              rate={(id, rating) => launchApi.rate(orbit.id, appId, id, rating)}
              ready={ready && c.prompt.trim() !== ""}
              notReady={x.notReady}
              beforeRun={flush}
            />
          </div>
          {canEdit && (
            <div hidden={tryTab !== "batch"}>
              <p className="field-hint">{x.batchDraftNote}</p>
              {specs.length === 0 ? <p className="field-hint">{x.noFieldsToRun}</p> : !ready || c.prompt.trim() === "" ? <p className="field-hint">{x.notReady}</p> : <BatchRunner specs={specs} client={batchClient} />}
            </div>
          )}
        </section>
      </div>
    </main>
  );
}

/** A collapsible group of settings. */
function Section(props: { title: string; open?: boolean; count?: number; children: ReactNode }) {
  return (
    <details className="agent-section" open={props.open}>
      <summary>
        <span>{props.title}</span>
        {props.count ? <span className="agent-section-count">{props.count}</span> : null}
      </summary>
      <div className="agent-section-body">{props.children}</div>
    </details>
  );
}
