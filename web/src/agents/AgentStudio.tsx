import { m } from "motion/react";
import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { ApiError, api, consoleChat, type Assistant, type Orbit, type Provider } from "../api";
import { VarEditor, specsOf, variablesOf } from "../components/VarEditor";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { AppLogsPage, AppMetricsPage } from "../launch/AppInsights";
import { SitePanel } from "../launch/SitePanel";
import { Link, navigate, useTitle } from "../router";
import { NotFound } from "../router/NotFound";
import { Access } from "../pages/Access";
import { Chat } from "../pages/Chat";
import { KnowledgePicker } from "../pages/KnowledgePicker";
import { ModelPicker } from "../pages/ModelPicker";
import { ToolsPicker } from "../pages/ToolsPicker";
import { AgentBuild } from "./AgentBuild";
import { AgentFiles } from "./AgentFiles";
import { SkillsManager } from "./SkillsManager";
import { DEFAULT_STEPS, DEFAULT_STRATEGY, type Draft } from "./agentDraft";
import { agentPath, agentsApi, type AgentApp, type AgentConfigFull, type StrategyInfo } from "./agentsApi";
import { useAgentText } from "./agentStrings";
import "./agents.css";

type SaveState = { kind: "idle" } | { kind: "saving" } | { kind: "saved" } | { kind: "error"; text: string; field?: string };
type View = "configure" | "access" | "logs" | "monitoring";

/**
 * One agent: Configure (settings on the left, Build / Preview on the right),
 * Access point, Logs and Monitoring. `view` is the URL section after the id
 * (absent: configure; "site" is shown with access). The draft saves itself.
 */
export function AgentStudio(props: {
  orbit: Orbit;
  agentId: string;
  providers: Provider[];
  view?: string;
  /** The orbit as logs and monitoring may see it; absent when the role has no access to them. */
  insights?: Orbit;
  onClose: () => void;
  /** Hide the built-in section tabs when the shell shows the sections itself. */
  hideTabs?: boolean;
}) {
  const { orbit, agentId, providers, insights, onClose, hideTabs } = props;
  const { t, lang: uiLang } = useI18n();
  const lang: "ru" | "en" = uiLang === "ru" ? "ru" : "en";
  const a = useAgentText();
  const [agent, setAgent] = useState<AgentApp | null>(null);
  const [draft, setDraft] = useState<Draft | null>(null);
  const [save, setSave] = useState<SaveState>({ kind: "idle" });
  const [loadError, setLoadError] = useState<string | null>(null);
  const [publishing, setPublishing] = useState(false);
  const [mode, setMode] = useState<"build" | "preview">("preview");
  const [strategies, setStrategies] = useState<StrategyInfo[]>([]);
  const canEdit = orbit.role !== "viewer";
  const pane: View = props.view === "access" || props.view === "site" ? "access" : props.view === "logs" ? "logs" : props.view === "monitoring" ? "monitoring" : "configure";

  const dirty = useRef(false);
  const timer = useRef<number | undefined>(undefined);
  const inflight = useRef<Promise<void> | null>(null);
  const draftRef = useRef<Draft | null>(null);
  draftRef.current = draft;

  const adopt = (x: AgentApp) => {
    setAgent(x);
    setDraft({ name: x.name, config: { ...x.config, params: x.config.params ?? {} } });
  };
  useEffect(() => {
    agentsApi.get(orbit.id, agentId).then(
      (x) => {
        if (x.config.kind !== "agent") {
          // An ordinary assistant opens in its own studio.
          navigate(`/o/${orbit.id}/assistants/${agentId}`, { replace: true });
          return;
        }
        adopt(x);
      },
      (e) => setLoadError(errorText(t, e)),
    );
    agentsApi.strategies().then(setStrategies, () => {});
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id, agentId]);

  const flush = useCallback(async () => {
    window.clearTimeout(timer.current);
    if (inflight.current) await inflight.current;
    if (!dirty.current || !draftRef.current) return;
    dirty.current = false;
    const d = draftRef.current;
    setSave({ kind: "saving" });
    inflight.current = agentsApi
      .update(orbit.id, agentId, d.name, d.config)
      .then(
        (x) => {
          setAgent(x);
          setSave(dirty.current ? { kind: "saving" } : { kind: "saved" });
        },
        (e) => setSave({ kind: "error", text: errorText(t, e), field: e instanceof ApiError ? e.field : undefined }),
      )
      .finally(() => {
        inflight.current = null;
      });
    await inflight.current;
  }, [orbit.id, agentId, t]);
  useEffect(() => () => void flush(), [flush]);

  const update = (fn: (d: Draft) => Draft) => {
    setDraft((d) => (d ? fn(d) : d));
    dirty.current = true;
    setSave({ kind: "saving" });
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => void flush(), 600);
  };
  const setConfig = (patch: Partial<AgentConfigFull>) => update((d) => ({ ...d, config: { ...d.config, ...patch } }));
  const setAgentCfg = (patch: Partial<NonNullable<AgentConfigFull["agent"]>>) =>
    update((d) => ({ ...d, config: { ...d.config, agent: { tools: [], ...d.config.agent, ...patch } } }));
  const setProfile = (patch: Partial<NonNullable<AgentConfigFull["profile"]>>) =>
    update((d) => ({ ...d, config: { ...d.config, profile: { ...d.config.profile, ...patch } } }));
  const replace = (next: Draft) => update(() => next);

  const tabs: { id: View; label: string }[] = [
    { id: "configure", label: a.secConfigure },
    { id: "access", label: a.secAccess },
    ...(insights
      ? ([
          { id: "logs", label: a.secLogs },
          { id: "monitoring", label: a.secMonitoring },
        ] as { id: View; label: string }[])
      : []),
  ];
  useTitle(draft?.name);

  if (loadError) {
    return (
      <main className="studio">
        <p className="form-error studio-load-error">
          {a.loadError}: {loadError}
        </p>
        <button className="btn btn-quiet" onClick={onClose}>
          {t.back}
        </button>
      </main>
    );
  }
  if (!agent || !draft) return <main className="studio" aria-busy="true" />;

  const c = draft.config;
  const bad = (field: string) => (save.kind === "error" && save.field === field) || undefined;
  const ready = Boolean(c.credential_id && c.model);
  const live = Boolean(agent.live) && !agent.changed;
  const status = !agent.live ? a.draft : agent.changed ? a.unpublished : a.published(agent.live.number);

  async function publish() {
    setPublishing(true);
    try {
      await flush();
      adopt((await api.publish(orbit.id, agentId)) as unknown as AgentApp);
    } catch (e) {
      setSave({ kind: "error", text: errorText(t, e) });
    } finally {
      setPublishing(false);
    }
  }

  const onAccessChange = (x: Assistant) => {
    const next = x as unknown as AgentApp;
    if (next.updated_at !== agent.updated_at) {
      window.clearTimeout(timer.current);
      dirty.current = false;
      adopt(next);
      navigate(agentPath(orbit.id, agentId));
    } else {
      setAgent(next);
    }
  };

  const strategyId = c.agent?.strategy || DEFAULT_STRATEGY;

  return (
    <main className="studio agent-studio">
      <header className="studio-head">
        <div className="agent-head-name">
          <Link className="btn-text agent-back" to={agentPath(orbit.id)} onClick={() => void flush()}>
            ← {a.back}
          </Link>
          <span className="agent-icon" aria-hidden="true">
            {c.profile?.icon || "🤖"}
          </span>
          <input
            className="studio-name"
            aria-label={a.name}
            value={draft.name}
            maxLength={80}
            readOnly={!canEdit}
            aria-invalid={bad("name")}
            onChange={(e) => update((d) => ({ ...d, name: e.target.value }))}
          />
        </div>
        <span className={`save-state save-${save.kind}`} role="status">
          {save.kind === "saving" ? a.saving : save.kind === "saved" ? a.saved : ""}
        </span>
        <div className="publish-box">
          <span className={`publish-status ${live ? "is-live" : ""}`}>
            <span className="publish-dot" aria-hidden="true" />
            {status}
          </span>
          {canEdit && (
            <button
              className="btn btn-primary"
              title={a.publishHint}
              disabled={publishing || !ready || (live && save.kind !== "saving")}
              onClick={publish}
            >
              {publishing ? a.publishing : a.publish}
            </button>
          )}
        </div>
      </header>

      {!hideTabs && (
        <nav className="agent-tabs" aria-label={a.tabsLabel}>
          {tabs.map((x) => (
            <Link
              key={x.id}
              to={agentPath(orbit.id, agentId, x.id === "configure" ? undefined : x.id)}
              aria-current={pane === x.id ? "page" : undefined}
              className="agent-tab"
            >
              {x.label}
            </Link>
          ))}
        </nav>
      )}

      {pane !== "configure" && (
        <div className="app-page">
          {(pane === "logs" || pane === "monitoring") && !insights ? (
            <NotFound what="tab" back={agentPath(orbit.id, agentId)} />
          ) : pane === "access" ? (
            <div className="agent-access">
              <Access orbit={orbit} assistant={agent as unknown as Assistant} onChange={onAccessChange} />
              <SitePanel
                orbitId={orbit.id}
                appId={agent.id}
                kind="assistant"
                canEdit={canEdit}
                code={agent.public.enabled ? agent.public.code : undefined}
                appName={agent.name}
              />
            </div>
          ) : pane === "logs" && insights ? (
            <AppLogsPage orbit={insights} appId={agent.id} />
          ) : insights ? (
            <AppMetricsPage orbit={insights} appId={agent.id} />
          ) : null}
        </div>
      )}

      {/* Kept mounted while another section is open, so the preview chat is not lost. */}
      <div className="studio-body" hidden={pane !== "configure"}>
        <section className="studio-config agent-config" aria-label={a.secConfigure}>
          {!canEdit && <p className="muted">{a.readOnly}</p>}
          {save.kind === "error" && (
            <p className="form-error" role="alert">
              {save.text}
            </p>
          )}
          <fieldset disabled={!canEdit} className="config-fields">
            <Section title={a.profile} open>
              <div className="field-pair agent-profile">
                <label className="field">
                  <span className="field-label">{a.icon}</span>
                  <input value={c.profile?.icon ?? ""} maxLength={16} aria-invalid={bad("icon")} onChange={(e) => setProfile({ icon: e.target.value })} />
                  <span className="field-hint">{a.iconHint}</span>
                </label>
                <label className="field">
                  <span className="field-label">{a.role}</span>
                  <input value={c.profile?.role ?? ""} maxLength={120} placeholder={a.rolePlaceholder} onChange={(e) => setProfile({ role: e.target.value })} />
                </label>
              </div>
              <label className="field">
                <span className="field-label">{a.description}</span>
                <textarea value={c.profile?.description ?? ""} rows={2} maxLength={1000} placeholder={a.descriptionPlaceholder} onChange={(e) => setProfile({ description: e.target.value })} />
              </label>
            </Section>

            <Section title={a.secModel} open>
              <ModelPicker
                orbitId={orbit.id}
                providers={providers}
                credentialId={c.credential_id}
                model={c.model}
                onChange={(credential_id, model) => setConfig({ credential_id, model })}
              />
              <div className="fallback-block">
                <span className="field-label">{a.fallbackModel}</span>
                <span className="field-hint">{a.fallbackHint}</span>
                <ModelPicker
                  orbitId={orbit.id}
                  providers={providers}
                  credentialId={c.fallback_credential_id ?? ""}
                  model={c.fallback_model ?? ""}
                  onChange={(fallback_credential_id, fallback_model) => setConfig({ fallback_credential_id, fallback_model })}
                />
              </div>
              <div className="field">
                <span className="field-label" id="agent-temp">
                  {a.creativity}: <strong>{c.params.temperature ?? a.providerDefault}</strong>
                </span>
                <div className="range-row">
                  <input
                    type="range"
                    min={0}
                    max={2}
                    step={0.1}
                    aria-labelledby="agent-temp"
                    value={c.params.temperature ?? 1}
                    onChange={(e) => setConfig({ params: { ...c.params, temperature: Number(e.target.value) } })}
                  />
                  {c.params.temperature !== undefined && (
                    <button type="button" className="btn-text" onClick={() => setConfig({ params: { ...c.params, temperature: undefined } })}>
                      {a.providerDefault}
                    </button>
                  )}
                </div>
              </div>
            </Section>

            <Section title={a.secInstructions} open>
              <label className="field">
                <span className="field-label">{a.instructions}</span>
                <textarea
                  className="prompt-input"
                  value={c.prompt}
                  rows={10}
                  maxLength={20000}
                  aria-invalid={bad("prompt")}
                  placeholder={a.instructionsExample}
                  onChange={(e) => setConfig({ prompt: e.target.value })}
                />
                <span className="field-hint">{a.instructionsHint}</span>
              </label>
              <VarEditor prompt={c.prompt} value={c.variables} disabled={!canEdit} onChange={(variables) => setConfig({ variables })} />
              <label className="field">
                <span className="field-label">{a.greeting}</span>
                <textarea value={c.greeting} rows={2} maxLength={2000} aria-invalid={bad("greeting")} onChange={(e) => setConfig({ greeting: e.target.value })} />
                <span className="field-hint">{a.greetingHint}</span>
              </label>
            </Section>

            <Section title={a.secSkills} count={c.agent?.skills?.length}>
              <span className="field-hint">{a.skillsHint}</span>
              <SkillsManager
                orbitId={orbit.id}
                canEdit={canEdit}
                attached={c.agent?.skills ?? []}
                onToggle={(id) => {
                  const cur = draftRef.current?.config.agent?.skills ?? [];
                  setAgentCfg({ skills: cur.includes(id) ? cur.filter((x) => x !== id) : [...cur, id] });
                }}
              />
            </Section>

            <Section title={a.secFiles}>
              <AgentFiles orbitId={orbit.id} agentId={agentId} canEdit={canEdit} />
            </Section>

            <Section title={a.secTools} count={c.agent?.tools?.length}>
              <ToolsPicker orbitId={orbit.id} value={c.agent} hideSteps onChange={(ag) => setConfig({ agent: { ...c.agent, ...ag } })} />
            </Section>

            <Section title={a.secKnowledge} count={c.knowledge?.libraries?.length}>
              <KnowledgePicker orbitId={orbit.id} value={c.knowledge} onChange={(knowledge) => setConfig({ knowledge })} />
            </Section>

            <Section title={a.secAdvanced}>
              <label className="field">
                <span className="field-label">{a.strategy}</span>
                <select value={strategyId} onChange={(e) => setAgentCfg({ strategy: e.target.value === DEFAULT_STRATEGY ? undefined : e.target.value })}>
                  {(strategies.length ? strategies : [{ id: DEFAULT_STRATEGY, name: { ru: "Вызов функций", en: "Function calling" } } as StrategyInfo]).map((s) => (
                    <option key={s.id} value={s.id}>
                      {s.name[lang]}
                    </option>
                  ))}
                </select>
                <span className="field-hint">{strategies.find((s) => s.id === strategyId)?.description[lang] ?? a.strategyHint}</span>
              </label>
              <label className="field steps-field">
                <span className="field-label">{a.maxSteps}</span>
                <input
                  type="number"
                  min={1}
                  max={20}
                  value={c.agent?.max_steps || DEFAULT_STEPS}
                  aria-invalid={bad("max_steps")}
                  onChange={(e) => setAgentCfg({ max_steps: Math.max(1, Math.min(20, Number(e.target.value) || DEFAULT_STEPS)) })}
                />
                <span className="field-hint">{a.maxStepsHint}</span>
              </label>
              <div className="field-pair">
                <label className="field">
                  <span className="field-label">{a.maxAnswer}</span>
                  <input
                    type="number"
                    min={0}
                    max={200000}
                    step={256}
                    value={c.params.max_tokens ?? 0}
                    aria-invalid={bad("max_tokens")}
                    onChange={(e) => setConfig({ params: { ...c.params, max_tokens: Math.max(0, Number(e.target.value) || 0) } })}
                  />
                  <span className="field-hint">{a.maxAnswerHint}</span>
                </label>
                <div className="field">
                  <span className="field-label" id="agent-mem">
                    {a.memory}: <strong>{c.history_tokens}</strong>
                  </span>
                  <input
                    type="range"
                    min={0}
                    max={32000}
                    step={1000}
                    aria-labelledby="agent-mem"
                    value={c.history_tokens}
                    onChange={(e) => setConfig({ history_tokens: Number(e.target.value) })}
                  />
                  <span className="field-hint">{a.memoryHint}</span>
                </div>
              </div>
            </Section>
          </fieldset>

          {canEdit && (
            <button
              className="btn-text danger-text"
              onClick={async () => {
                if (!window.confirm(a.confirmDelete)) return;
                window.clearTimeout(timer.current);
                dirty.current = false;
                try {
                  await api.deleteAssistant(orbit.id, agentId);
                  onClose();
                } catch (e) {
                  setSave({ kind: "error", text: errorText(t, e) });
                }
              }}
            >
              {a.deleteAgent}
            </button>
          )}
        </section>

        <section className="studio-chat" aria-label={mode === "build" ? a.modeBuild : a.modePreview}>
          <div className="mode-switch" role="tablist" aria-label={a.modes}>
            {(
              [
                ["build", a.modeBuild],
                ["preview", a.modePreview],
              ] as const
            ).map(([id, label]) => (
              <button key={id} role="tab" aria-selected={mode === id} onClick={() => flush().then(() => setMode(id))}>
                {mode === id && <m.span className="mode-pill" layoutId="agent-mode" transition={{ type: "spring", stiffness: 500, damping: 40 }} />}
                <span>{label}</span>
              </button>
            ))}
          </div>
          {mode === "build" ? (
            <AgentBuild orbitId={orbit.id} agentId={agentId} draft={draft} ready={ready} canEdit={canEdit} beforeSend={flush} onApply={replace} />
          ) : (
            <Chat
              backend={consoleChat(orbit.id, agent.id)}
              scope={agent.id}
              title={a.modePreview}
              details
              greeting={c.greeting}
              variables={variablesOf(c.prompt)}
              specs={specsOf(c.prompt, c.variables)}
              ready={ready}
              beforeSend={flush}
            />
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
