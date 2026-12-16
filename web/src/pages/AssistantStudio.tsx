import { m } from "motion/react";
import { useCallback, useEffect, useRef, useState } from "react";
import {
  api,
  ApiError,
  consoleChat,
  type Assistant,
  type AssistantConfig,
  type Orbit,
  type Provider,
} from "../api";
import { appPath, navigate, orbitPath, useTitle } from "../router";
import { NotFound } from "../router/NotFound";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { VarEditor, specsOf, variablesOf } from "../components/VarEditor";
import { AccessPoint } from "../launch/AccessPoint";
import { AnnotationsPage } from "../launch/Annotations";
import { Chat } from "./Chat";
import { Compare } from "./Compare";
import { KnowledgePicker } from "./KnowledgePicker";
import { ToolsPicker } from "./ToolsPicker";
import { ModelPicker } from "./ModelPicker";
import { AppFrame, type AppNavProps, type AppSection } from "../shell/AppNav";
import { useShellText } from "../shell/shellStrings";
import { PublishMenu } from "../shell/PublishMenu";
import { useAppMenu } from "../shell/appActions";
import { AppLogsPage, AppMetricsPage } from "../launch/AppInsights";

type Draft = { name: string; config: AssistantConfig };
type SaveState =
  | { kind: "idle" }
  | { kind: "saving" }
  | { kind: "saved" }
  | { kind: "error"; text: string; field?: string };


type View = "setup" | "access" | "logs" | "annotations" | "monitoring";

/**
 * One assistant: its own panel of sections on the left (setup, access, page,
 * conversations, metrics). Setup is the editor with a live chat beside it; the
 * other sections are pages. The draft lives here, so it survives a section change.
 */
export function AssistantStudio(props: {
  orbit: Orbit;
  assistantId: string;
  providers: Provider[];
  /** The section lives in the URL, so a reload or a shared link keeps it. Absent: setup. */
  view?: string;
  /** The orbit as the logs and metrics may see it; absent when the role has no access to them. */
  insights?: Orbit;
  onClose: () => void;
}) {
  const { orbit, assistantId, providers, view, insights, onClose } = props;
  const { t } = useI18n();
  const [assistant, setAssistant] = useState<Assistant | null>(null);
  const [draft, setDraft] = useState<Draft | null>(null);
  const [save, setSave] = useState<SaveState>({ kind: "idle" });
  const [loadError, setLoadError] = useState<string | null>(null);
  const st = useShellText();
  const pane = (view ?? "setup") as View;
  const base = appPath(orbit.id, assistantId);
  const sections: (AppSection & { id: View })[] = [
    { id: "setup", to: base, label: st.secOrchestrate, icon: "settings" },
    { id: "access", to: appPath(orbit.id, assistantId, "access"), label: st.secAccessPoint, icon: "key" },
    ...(insights ? ([{ id: "logs", to: appPath(orbit.id, assistantId, "logs"), label: st.secJournal, icon: "chat" }] as const) : []),
    { id: "annotations", to: appPath(orbit.id, assistantId, "annotations"), label: st.secAnnotations, icon: "annotate" },
    ...(insights ? ([{ id: "monitoring", to: appPath(orbit.id, assistantId, "monitoring"), label: st.secMonitoring, icon: "pulse" }] as const) : []),
  ];
  const current = sections.find((x) => x.id === pane);
  useTitle(draft?.name && current ? `${current.label} — ${draft.name}` : draft?.name);
  const [publishing, setPublishing] = useState(false);
  const [mode, setMode] = useState<"preview" | "compare">("preview");
  const canEdit = orbit.role !== "viewer";

  const dirty = useRef(false);
  const timer = useRef<number | undefined>(undefined);
  const inflight = useRef<Promise<void> | null>(null);
  const draftRef = useRef<Draft | null>(null);
  draftRef.current = draft;

  useEffect(() => {
    api.assistant(orbit.id, assistantId).then(
      (a) => {
        setAssistant(a);
        setDraft({
          name: a.name,
          config: { ...a.config, params: a.config.params ?? {} },
        });
      },
      (e) => setLoadError(errorText(t, e)),
    );
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id, assistantId]);

  const flush = useCallback(async () => {
    window.clearTimeout(timer.current);
    if (inflight.current) await inflight.current;
    if (!dirty.current || !draftRef.current) return;
    dirty.current = false;
    const d = draftRef.current;
    setSave({ kind: "saving" });
    inflight.current = api
      .updateAssistant(orbit.id, assistantId, d.name, d.config)
      .then(
        (a) => {
          setAssistant(a);
          setSave(dirty.current ? { kind: "saving" } : { kind: "saved" });
        },
        (e) =>
          setSave({
            kind: "error",
            text: errorText(t, e),
            field: e instanceof ApiError ? e.field : undefined,
          }),
      )
      .finally(() => {
        inflight.current = null;
      });
    await inflight.current;
  }, [orbit.id, assistantId, t]);

  // Save shortly after the last change, and before leaving.
  useEffect(() => () => void flush(), [flush]);

  const update = (fn: (d: Draft) => Draft) => {
    setDraft((d) => (d ? fn(d) : d));
    dirty.current = true;
    setSave({ kind: "saving" });
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => void flush(), 600);
  };
  const setConfig = (patch: Partial<AssistantConfig>) =>
    update((d) => ({ ...d, config: { ...d.config, ...patch } }));

  const menu = useAppMenu({
    orbit,
    appId: assistantId,
    kind: "assistant",
    beforeDelete: () => {
      window.clearTimeout(timer.current);
      dirty.current = false;
    },
    onDeleted: onClose,
    onError: (text) => setSave({ kind: "error", text }),
  });
  const navFor = (name?: string, status?: AppNavProps["status"]): AppNavProps => ({
    back: { to: orbitPath(orbit.id, "studio"), label: st.backStudio, before: () => flush() },
    glyph: "assistants",
    name,
    kind: st.kindAssistant,
    status,
    sections,
    menu: name === undefined ? undefined : menu,
    activeId: current?.id ?? "setup",
    navLabel: st.appNavLabel,
  });

  if (loadError) {
    return (
      <AppFrame nav={navFor()}>
        <main className="studio">
          <p className="form-error studio-load-error">{loadError}</p>
          <button className="btn btn-quiet" onClick={onClose}>
            {t.back}
          </button>
        </main>
      </AppFrame>
    );
  }
  if (!assistant || !draft) {
    return (
      <AppFrame nav={navFor()}>
        <main className="studio" aria-busy="true" />
      </AppFrame>
    );
  }

  const c = draft.config;
  const bad = (field: string) =>
    (save.kind === "error" && save.field === field) || undefined;
  const ready = Boolean(c.credential_id && c.model);

  // Server-side changes from the Access pane; a restored version replaces the draft.
  const adopt = (a: Assistant) => {
    if (a.updated_at !== assistant.updated_at) {
      window.clearTimeout(timer.current);
      dirty.current = false;
      setDraft({
        name: a.name,
        config: { ...a.config, params: a.config.params ?? {} },
      });
      navigate(base);
    }
    setAssistant(a);
  };

  async function publish() {
    setPublishing(true);
    try {
      await flush();
      setAssistant(await api.publish(orbit.id, assistantId));
    } catch (e) {
      setSave({ kind: "error", text: errorText(t, e) });
    } finally {
      setPublishing(false);
    }
  }

  const status = !assistant.live
    ? t.notPublished
    : assistant.changed
      ? t.unpublished
      : t.liveVersion(assistant.live.number);
  const live = Boolean(assistant.live) && !assistant.changed;

  return (
    <AppFrame nav={navFor(draft.name, { live, label: status })}>
    <main className="studio">
      <header className="studio-head">
        <input
          className="studio-name"
          aria-label={t.assistantName}
          value={draft.name}
          maxLength={80}
          readOnly={!canEdit}
          aria-invalid={bad("name")}
          onChange={(e) => update((d) => ({ ...d, name: e.target.value }))}
        />
        <span className={`save-state save-${save.kind}`} role="status">
          {save.kind === "saving"
            ? t.saving
            : save.kind === "saved"
              ? t.saved
              : ""}
        </span>
        <div className="publish-box">
          <span
            className={`publish-status ${assistant.live && !assistant.changed ? "is-live" : ""}`}
          >
            <span className="publish-dot" aria-hidden="true" />
            {status}
          </span>
          <PublishMenu
            publish={
              canEdit
                ? {
                    label: publishing ? t.publishing : t.publish,
                    title: t.publishHint,
                    disabled: publishing || !ready || (Boolean(assistant.live) && !assistant.changed && save.kind !== "saving"),
                    onClick: publish,
                  }
                : undefined
            }
            items={[
              ...(assistant.public.enabled && assistant.public.code
                ? [{ id: "open", label: st.pmOpenWebApp, icon: "external" as const, href: `/c/${assistant.public.code}` }]
                : []),
              { id: "access", label: st.pmAccess, icon: "key" as const, to: appPath(orbit.id, assistantId, "access") },
            ]}
          />
        </div>
      </header>

      {pane !== "setup" && (
        <div className="app-page">
          {!current || ((pane === "logs" || pane === "monitoring") && !insights) ? (
            <NotFound what="tab" back={base} />
          ) : (
            <>
              <h2 className="app-page-title">{current.label}</h2>
              {pane === "access" ? (
                <AccessPoint orbit={orbit} canEdit={canEdit} kind="assistant" assistant={assistant} onAssistant={adopt} />
              ) : pane === "annotations" ? (
                <AnnotationsPage orbitId={orbit.id} appId={assistant.id} canEdit={canEdit} />
              ) : pane === "logs" && insights ? (
                <AppLogsPage orbit={insights} appId={assistant.id} />
              ) : insights ? (
                <AppMetricsPage orbit={insights} appId={assistant.id} />
              ) : null}
            </>
          )}
        </div>
      )}

      {/* Kept mounted while another section is open, so the preview chat is not lost. */}
      <div
        className={`studio-body ${mode === "compare" ? "is-comparing" : ""}`}
        hidden={pane !== "setup"}
      >
        <section className="studio-config" aria-label={t.instructions}>
          <>
              {!canEdit && <p className="muted">{t.readOnly}</p>}
              {save.kind === "error" && (
                <p className="form-error" role="alert">
                  {save.text}
                </p>
              )}
              <fieldset disabled={!canEdit} className="config-fields">
                <ModelPicker
                  orbitId={orbit.id}
                  providers={providers}
                  credentialId={c.credential_id}
                  model={c.model}
                  onChange={(credential_id, model) =>
                    setConfig({ credential_id, model })
                  }
                />
                <div className="fallback-block">
                  <span className="field-label">{t.fallbackModel}</span>
                  <span className="field-hint">{t.fallbackHint}</span>
                  <ModelPicker
                    orbitId={orbit.id}
                    providers={providers}
                    credentialId={c.fallback_credential_id ?? ""}
                    model={c.fallback_model ?? ""}
                    onChange={(fallback_credential_id, fallback_model) =>
                      setConfig({ fallback_credential_id, fallback_model })
                    }
                  />
                </div>

                <label className="field">
                  <span className="field-label">{t.instructions}</span>
                  <textarea
                    className="prompt-input"
                    value={c.prompt}
                    rows={10}
                    maxLength={20000}
                    aria-invalid={bad("prompt")}
                    onChange={(e) => setConfig({ prompt: e.target.value })}
                    placeholder={t.instructionsExample}
                  />
                  <span className="field-hint">{t.instructionsHint}</span>
                </label>
                <VarEditor prompt={c.prompt} value={c.variables} disabled={!canEdit} onChange={(variables) => setConfig({ variables })} />

                <KnowledgePicker
                  orbitId={orbit.id}
                  value={c.knowledge}
                  onChange={(knowledge) => setConfig({ knowledge })}
                />

                <ToolsPicker
                  orbitId={orbit.id}
                  value={c.agent}
                  onChange={(agent) => setConfig({ agent })}
                />

                <label className="field">
                  <span className="field-label">{t.greeting}</span>
                  <textarea
                    value={c.greeting}
                    rows={2}
                    maxLength={2000}
                    aria-invalid={bad("greeting")}
                    onChange={(e) => setConfig({ greeting: e.target.value })}
                  />
                  <span className="field-hint">{t.greetingHint}</span>
                </label>

                <div className="field">
                  <span className="field-label" id="temp-label">
                    {t.creativity}:{" "}
                    <strong>{c.params.temperature ?? t.providerDefault}</strong>
                  </span>
                  <div className="range-row">
                    <input
                      type="range"
                      min={0}
                      max={2}
                      step={0.1}
                      aria-labelledby="temp-label"
                      value={c.params.temperature ?? 1}
                      onChange={(e) =>
                        setConfig({
                          params: {
                            ...c.params,
                            temperature: Number(e.target.value),
                          },
                        })
                      }
                    />
                    {c.params.temperature !== undefined && (
                      <button
                        type="button"
                        className="btn-text"
                        onClick={() =>
                          setConfig({
                            params: { ...c.params, temperature: undefined },
                          })
                        }
                      >
                        {t.providerDefault}
                      </button>
                    )}
                  </div>
                  <span className="field-hint">{t.creativityHint}</span>
                </div>

                <div className="field-pair">
                  <label className="field">
                    <span className="field-label">{t.maxAnswer}</span>
                    <input
                      type="number"
                      min={0}
                      max={200000}
                      step={256}
                      value={c.params.max_tokens ?? 0}
                      aria-invalid={bad("max_tokens")}
                      onChange={(e) =>
                        setConfig({
                          params: {
                            ...c.params,
                            max_tokens: Math.max(
                              0,
                              Number(e.target.value) || 0,
                            ),
                          },
                        })
                      }
                    />
                    <span className="field-hint">{t.maxAnswerHint}</span>
                  </label>
                  <div className="field">
                    <span className="field-label" id="mem-label">
                      {t.memory}: <strong>{c.history_tokens}</strong>
                    </span>
                    <input
                      type="range"
                      min={0}
                      max={32000}
                      step={1000}
                      aria-labelledby="mem-label"
                      value={c.history_tokens}
                      onChange={(e) =>
                        setConfig({ history_tokens: Number(e.target.value) })
                      }
                    />
                    <span className="field-hint">{t.memoryHint}</span>
                  </div>
                </div>
              </fieldset>

          </>
        </section>

        <section
          className="studio-chat"
          aria-label={mode === "compare" ? t.modeCompare : t.preview}
        >
          <div className="mode-switch" role="tablist">
            {(
              [
                ["preview", t.modePreview],
                ["compare", t.modeCompare],
              ] as const
            ).map(([id, label]) => (
              <button
                key={id}
                role="tab"
                aria-selected={mode === id}
                onClick={() => flush().then(() => setMode(id))}
              >
                {mode === id && (
                  <m.span
                    className="mode-pill"
                    layoutId="studio-mode"
                    transition={{ type: "spring", stiffness: 500, damping: 40 }}
                  />
                )}
                <span>{label}</span>
              </button>
            ))}
          </div>
          {mode === "compare" ? (
            <Compare
              orbitId={orbit.id}
              assistantId={assistant.id}
              providers={providers}
              current={{ credentialId: c.credential_id, model: c.model }}
              variables={variablesOf(c.prompt)}
              specs={specsOf(c.prompt, c.variables)}
              canEdit={canEdit}
              beforeSend={flush}
              onUseModel={(credential_id, model) =>
                setConfig({ credential_id, model })
              }
            />
          ) : (
            <Chat
              backend={consoleChat(orbit.id, assistant.id)}
              scope={assistant.id}
              title={t.preview}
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
    </AppFrame>
  );
}
