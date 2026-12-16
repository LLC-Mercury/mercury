import { AnimatePresence, m } from "motion/react";
import { useEffect, useState, type FormEvent } from "react";
import { api, type Provider } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { CopyField } from "../pages/Access";
import { accentColor, accents, launchApi, type Annotation, type AppKind, type AudioModel, type Site } from "./client";
import { PublishTemplate } from "../templates/PublishTemplate";
import { useLaunchText } from "./strings";

type Props = {
  orbitId: string;
  appId: string;
  kind: AppKind;
  canEdit: boolean;
  /** The public code, when the link is on. */
  code?: string;
  appName: string;
  /** Parts shown elsewhere: the ready answers have their own section, the MCP server its own card. */
  omit?: ("annotations" | "mcp")[];
  /** A text generator: no chat starters, interface choice, follow-ups or microphone. */
  textGen?: boolean;
};

/**
 * SitePanel sets how an app's public page looks and who may open it, and
 * hands out the ways to reach it: the website widget, MCP and a blueprint.
 */
export function SitePanel({ orbitId, appId, kind, canEdit, code, appName, omit = [], textGen }: Props) {
  const lt = useLaunchText();
  const { t } = useI18n();
  const [site, setSite] = useState<Site | null>(null);
  const [saved, setSaved] = useState<Site | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [flash, setFlash] = useState(false);
  const [providers, setProviders] = useState<Provider[]>([]);

  useEffect(() => {
    api.providers(orbitId).then(setProviders, () => undefined);
  }, [orbitId]);

  useEffect(() => {
    launchApi.site(orbitId, appId).then(
      (s) => {
        setSite(s);
        setSaved(s);
      },
      (e) => setError(errorText(t, e)),
    );
  }, [orbitId, appId, t]);

  if (!site) {
    return error ? (
      <p className="form-error" role="alert">
        {error}
      </p>
    ) : null;
  }
  const set = (patch: Partial<Site>) => setSite({ ...site, ...patch });
  const dirty = JSON.stringify(site) !== JSON.stringify(saved);
  const chat = kind !== "flow" && !textGen;

  async function save(e: FormEvent) {
    e.preventDefault();
    if (!site) return;
    setBusy(true);
    setError(null);
    try {
      const s = await launchApi.saveSite(orbitId, appId, { ...site, starters: site.starters.filter((x) => x.trim()) });
      setSite(s);
      setSaved(s);
      setFlash(true);
      window.setTimeout(() => setFlash(false), 1800);
    } catch (err) {
      setError(errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  const starters = [...site.starters];
  while (starters.length < 4) starters.push("");

  return (
    <div className="site-panel">
      <form className="access-block site-form" aria-labelledby={`site-${appId}`} onSubmit={save}>
        <h3 id={`site-${appId}`}>{lt.pageTitle}</h3>
        <p className="muted">{lt.pageHint}</p>
        <fieldset disabled={!canEdit} className="site-fields">
          <div className="site-row">
            <label className="field site-icon">
              <span className="field-label">{lt.icon}</span>
              <input value={site.icon} maxLength={8} placeholder="✦" aria-describedby={`icon-${appId}`} onChange={(e) => set({ icon: e.target.value })} />
              <span className="field-hint" id={`icon-${appId}`}>
                {lt.iconHint}
              </span>
            </label>
            <label className="field">
              <span className="field-label">{lt.title}</span>
              <input value={site.title} maxLength={80} placeholder={appName} onChange={(e) => set({ title: e.target.value })} />
              <span className="field-hint">{lt.titleHint}</span>
            </label>
          </div>
          <label className="field">
            <span className="field-label">{lt.description}</span>
            <textarea value={site.description} maxLength={500} rows={2} placeholder={lt.descriptionHint} onChange={(e) => set({ description: e.target.value })} />
          </label>

          <div className="field" role="radiogroup" aria-label={lt.accent}>
            <span className="field-label">{lt.accent}</span>
            <div className="swatches">
              {accents.map((a) => (
                <button
                  key={a}
                  type="button"
                  role="radio"
                  aria-checked={site.accent === a}
                  className="swatch"
                  data-accent={a}
                  title={lt.accents[a]}
                  aria-label={lt.accents[a]}
                  onClick={() => set({ accent: a })}
                >
                  {site.accent === a && <m.span layoutId={`swatch-${appId}`} className="swatch-ring" transition={{ type: "spring", stiffness: 500, damping: 32 }} />}
                </button>
              ))}
            </div>
          </div>

          {chat && (
            <div className="field">
              <span className="field-label">{lt.starters}</span>
              <span className="field-hint">{lt.startersHint}</span>
              <div className="starter-inputs">
                {starters.map((s, i) => (
                  <input
                    key={i}
                    value={s}
                    maxLength={200}
                    aria-label={lt.starter(i + 1)}
                    placeholder={lt.starter(i + 1)}
                    onChange={(e) => {
                      const next = [...starters];
                      next[i] = e.target.value;
                      set({ starters: next.filter((x, k) => x || k < next.length - 1).slice(0, 4) });
                    }}
                  />
                ))}
              </div>
            </div>
          )}

          {kind === "assistant" && !textGen && (
            <Choice
              label={lt.interface}
              value={site.interface}
              onChange={(v) => set({ interface: v as Site["interface"] })}
              options={[
                ["chat", lt.interfaceChat, lt.interfaceChatHint],
                ["writer", lt.interfaceWriter, lt.interfaceWriterHint],
              ]}
            />
          )}
          <Choice
            label={lt.access}
            value={site.access}
            onChange={(v) => set({ access: v as Site["access"] })}
            options={[
              ["link", lt.accessLink, ""],
              ["members", lt.accessMembers, lt.accessMembersHint],
            ]}
          />

          <div className="field">
            <span className="field-label">{lt.options}</span>
            <div className="site-checks">
              <Check checked={site.feedback} onChange={(v) => set({ feedback: v })} label={lt.feedback} />
              {kind === "assistant" && !textGen && site.interface === "chat" && (
                <Check checked={site.follow_ups} onChange={(v) => set({ follow_ups: v })} label={lt.followUps} hint={lt.followUpsHint} />
              )}
              <Check checked={site.read_aloud} onChange={(v) => set({ read_aloud: v })} label={lt.readAloud} hint={lt.readAloudHint} />
              <Check checked={site.branding} onChange={(v) => set({ branding: v })} label={lt.branding} />
            </div>
          </div>

          {chat && <VoiceFields voice={site.voice} providers={providers} onChange={(voice) => set({ voice })} />}

          <Choice
            label={lt.widgetPosition}
            value={site.widget_position}
            onChange={(v) => set({ widget_position: v as Site["widget_position"] })}
            options={[
              ["right", lt.widgetRight, ""],
              ["left", lt.widgetLeft, ""],
            ]}
          />
          <OriginsField appId={appId} value={site.embed_origins} onChange={(embed_origins) => set({ embed_origins })} />
        </fieldset>
        {canEdit && (
          <div className="access-actions">
            <button className="btn btn-primary" disabled={busy || !dirty}>
              {lt.save}
            </button>
            <AnimatePresence>
              {flash && (
                <m.span className="muted" initial={{ opacity: 0, x: -6 }} animate={{ opacity: 1, x: 0 }} exit={{ opacity: 0 }}>
                  {lt.saved}
                </m.span>
              )}
            </AnimatePresence>
          </div>
        )}
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
      </form>

      {kind === "assistant" && !omit.includes("annotations") && (
        <ReadyAnswers orbitId={orbitId} appId={appId} canEdit={canEdit} site={saved ?? site} onSite={(s) => (setSite(s), setSaved(s))} />
      )}

      <Embed code={code} accent={site.accent} kind={kind} />
      {!omit.includes("mcp") && <Mcp kind={kind} code={code} open={saved?.access === "link"} />}
      <Blueprint orbitId={orbitId} appId={appId} />
      <PublishTemplate orbitId={orbitId} appId={appId} appName={appName} canEdit={canEdit} />
    </div>
  );
}

function Choice({ label, value, onChange, options }: { label: string; value: string; onChange: (v: string) => void; options: [string, string, string][] }) {
  return (
    <div className="field" role="radiogroup" aria-label={label}>
      <span className="field-label">{label}</span>
      <div className="choice">
        {options.map(([v, name, hint]) => (
          <label key={v} className="choice-item" data-on={value === v}>
            <input type="radio" checked={value === v} onChange={() => onChange(v)} />
            <span>
              <span className="choice-name">{name}</span>
              {hint && <span className="field-hint">{hint}</span>}
            </span>
          </label>
        ))}
      </div>
    </div>
  );
}

function Check({ checked, onChange, label, hint }: { checked: boolean; onChange: (v: boolean) => void; label: string; hint?: string }) {
  return (
    <label className="check">
      <input type="checkbox" checked={checked} onChange={(e) => onChange(e.target.checked)} />
      <span>
        {label}
        {hint && <span className="field-hint check-hint">{hint}</span>}
      </span>
    </label>
  );
}

/** ReadyAnswers lists an assistant's ready answers and the switch that uses them. */
export function ReadyAnswers({ orbitId, appId, canEdit, site, onSite }: { orbitId: string; appId: string; canEdit: boolean; site: Site; onSite: (s: Site) => void }) {
  const lt = useLaunchText();
  const { t } = useI18n();
  const [list, setList] = useState<Annotation[] | null>(null);
  const [q, setQ] = useState("");
  const [edit, setEdit] = useState<{ id?: string; question: string; answer: string } | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [threshold, setThreshold] = useState(site.annotations.threshold);

  useEffect(() => setThreshold(site.annotations.threshold), [site.annotations.threshold]);
  useEffect(() => {
    const id = window.setTimeout(() => launchApi.annotations(orbitId, appId, q).then(setList, (e) => setError(errorText(t, e))), q ? 250 : 0);
    return () => window.clearTimeout(id);
  }, [orbitId, appId, q, t]);

  const saveSite = async (patch: Partial<Site["annotations"]>) => {
    setError(null);
    try {
      onSite(await launchApi.saveSite(orbitId, appId, { ...site, annotations: { ...site.annotations, ...patch } }));
    } catch (e) {
      setError(errorText(t, e));
    }
  };

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (!edit || !edit.question.trim() || !edit.answer.trim()) return;
    setError(null);
    try {
      if (edit.id) {
        await launchApi.updateAnnotation(orbitId, appId, edit.id, edit.question, edit.answer);
        setList((l) => l?.map((a) => (a.id === edit.id ? { ...a, question: edit.question, answer: edit.answer } : a)) ?? null);
      } else {
        const a = await launchApi.createAnnotation(orbitId, appId, edit.question, edit.answer);
        setList((l) => [a, ...(l ?? [])]);
      }
      setEdit(null);
    } catch (err) {
      setError(errorText(t, err));
    }
  }

  return (
    <section className="access-block" aria-labelledby={`ready-${appId}`}>
      <h3 id={`ready-${appId}`}>{lt.readyTitle}</h3>
      <p className="muted">{lt.readyHint}</p>
      <label className="check">
        <input type="checkbox" checked={site.annotations.enabled} disabled={!canEdit} onChange={(e) => saveSite({ enabled: e.target.checked })} />
        {lt.readyOn}
      </label>
      {site.annotations.enabled && (
        <label className="field ready-threshold">
          <span className="field-label">
            {lt.threshold}: <strong>{lt.thresholdValue(threshold)}</strong>
          </span>
          <input
            type="range"
            min={0.5}
            max={1}
            step={0.01}
            value={threshold}
            disabled={!canEdit}
            onChange={(e) => setThreshold(Number(e.target.value))}
            onPointerUp={() => threshold !== site.annotations.threshold && saveSite({ threshold })}
            onKeyUp={() => threshold !== site.annotations.threshold && saveSite({ threshold })}
          />
        </label>
      )}
      <div className="ready-bar">
        <input type="search" value={q} placeholder={lt.search} aria-label={lt.search} onChange={(e) => setQ(e.target.value)} />
        {canEdit && !edit && (
          <button className="btn btn-quiet" onClick={() => setEdit({ question: "", answer: "" })}>
            {lt.addReady}
          </button>
        )}
      </div>
      <AnimatePresence initial={false}>
        {edit && (
          <m.form className="ready-edit" onSubmit={submit} initial={{ opacity: 0, height: 0 }} animate={{ opacity: 1, height: "auto" }} exit={{ opacity: 0, height: 0 }}>
            <label className="field">
              <span className="field-label">{lt.question}</span>
              <input value={edit.question} maxLength={2000} autoFocus onChange={(e) => setEdit({ ...edit, question: e.target.value })} />
            </label>
            <label className="field">
              <span className="field-label">{lt.answer}</span>
              <textarea value={edit.answer} maxLength={20000} rows={4} onChange={(e) => setEdit({ ...edit, answer: e.target.value })} />
            </label>
            <div className="access-actions">
              <button className="btn btn-primary" disabled={!edit.question.trim() || !edit.answer.trim()}>
                {lt.save}
              </button>
              <button type="button" className="btn-text" onClick={() => setEdit(null)}>
                {lt.cancel}
              </button>
            </div>
          </m.form>
        )}
      </AnimatePresence>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {list && list.length === 0 && !q && <p className="access-note">{lt.noReady}</p>}
      {list && list.length > 0 && (
        <ul className="ready-list">
          {list.map((a) => (
            <li key={a.id}>
              <p className="ready-q">{a.question}</p>
              <p className="ready-a">{a.answer}</p>
              <div className="ready-meta">
                <span className="muted">{lt.hits(a.hits)}</span>
                {canEdit && (
                  <>
                    <button className="btn-text" onClick={() => setEdit({ id: a.id, question: a.question, answer: a.answer })}>
                      {lt.edit}
                    </button>
                    <button
                      className="btn-text danger-text"
                      onClick={async () => {
                        if (!window.confirm(lt.confirmDelete)) return;
                        try {
                          await launchApi.deleteAnnotation(orbitId, appId, a.id);
                          setList((l) => l?.filter((x) => x.id !== a.id) ?? null);
                        } catch (err) {
                          setError(errorText(t, err));
                        }
                      }}
                    >
                      {lt.delete}
                    </button>
                  </>
                )}
              </div>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

/** OriginsField edits the list of sites as lines of text, so Enter can add one. */
function OriginsField({ appId, value, onChange }: { appId: string; value: string[]; onChange: (v: string[]) => void }) {
  const lt = useLaunchText();
  const [text, setText] = useState(value.join("\n"));
  useEffect(() => setText((cur) => (cur.split(/\s+/).filter(Boolean).join("\n") === value.join("\n") ? cur : value.join("\n"))), [value]);
  return (
    <label className="field">
      <span className="field-label">{lt.embedOrigins}</span>
      <textarea
        value={text}
        rows={2}
        maxLength={2000}
        placeholder="https://example.com"
        aria-describedby={`origins-${appId}`}
        onChange={(e) => {
          setText(e.target.value);
          onChange(e.target.value.split(/\s+/).filter(Boolean));
        }}
      />
      <span className="field-hint" id={`origins-${appId}`}>
        {lt.embedOriginsHint}
      </span>
    </label>
  );
}

/** VoiceFields picks the speech models of a page: reading aloud and dictation. */
function VoiceFields({ voice, providers, onChange }: { voice: Site["voice"]; providers: Provider[]; onChange: (v: Site["voice"]) => void }) {
  const lt = useLaunchText();
  const row = (kind: "tts" | "stt") => {
    const m = voice[kind];
    const set = (patch: Partial<AudioModel> | null) => {
      if (patch === null) return onChange({ ...voice, [kind]: null });
      const cur = m ?? { credential_id: providers[0]?.id ?? "", model: "", ...(kind === "tts" ? { voice: "alloy", format: "mp3" as const } : {}) };
      onChange({ ...voice, [kind]: { ...cur, ...patch } });
    };
    return (
      <div className="field voice-row" role="group" aria-label={kind === "tts" ? lt.ttsTitle : lt.sttTitle}>
        <label className="check">
          <input type="checkbox" checked={!!m} disabled={providers.length === 0} onChange={(e) => (e.target.checked ? set({}) : set(null))} />
          <span>
            {kind === "tts" ? lt.ttsTitle : lt.sttTitle}
            <span className="field-hint check-hint">{kind === "tts" ? lt.ttsModelHint : lt.sttModelHint}</span>
          </span>
        </label>
        {m && (
          <div className="voice-fields">
            <label className="field">
              <span className="field-label">{lt.voiceProvider}</span>
              <select value={m.credential_id} onChange={(e) => set({ credential_id: e.target.value })}>
                {providers.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name}
                  </option>
                ))}
              </select>
            </label>
            <label className="field">
              <span className="field-label">{lt.voiceModel}</span>
              <input value={m.model} maxLength={200} placeholder={kind === "tts" ? "tts-1" : "whisper-1"} onChange={(e) => set({ model: e.target.value })} />
            </label>
            {kind === "tts" && (
              <>
                <label className="field">
                  <span className="field-label">{lt.voiceName}</span>
                  <input value={m.voice ?? ""} maxLength={64} placeholder="alloy" onChange={(e) => set({ voice: e.target.value })} />
                </label>
                <label className="field">
                  <span className="field-label">{lt.voiceFormat}</span>
                  <select value={m.format ?? "mp3"} onChange={(e) => set({ format: e.target.value as "mp3" | "opus" })}>
                    <option value="mp3">mp3</option>
                    <option value="opus">opus</option>
                  </select>
                </label>
              </>
            )}
          </div>
        )}
      </div>
    );
  };
  return (
    <div className="field">
      <span className="field-label">{lt.voiceTitle}</span>
      <span className="field-hint">{providers.length === 0 ? lt.voiceNoProviders : lt.voiceHint}</span>
      {row("tts")}
      {row("stt")}
    </div>
  );
}

function Embed({ code, accent, kind }: { code?: string; accent: Site["accent"]; kind: AppKind }) {
  const lt = useLaunchText();
  const snippet = code
    ? `<script src="${location.origin}/embed.js" data-mercury="${code}" data-color="${accentColor[accent]}"${kind === "flow" ? ' data-icon="▶"' : ""} defer></script>`
    : "";
  return (
    <section className="access-block">
      <h3>{lt.embedTitle}</h3>
      {code ? (
        <>
          <p className="muted">{lt.embedHint}</p>
          <CopyField value={snippet} label={lt.embedTitle} />
          <p className="field-hint">{lt.embedModeHint}</p>
        </>
      ) : (
        <p className="access-note">{lt.embedNeedsLink}</p>
      )}
    </section>
  );
}

export function Mcp({ kind, code, open }: { kind: AppKind; code?: string; open: boolean }) {
  const lt = useLaunchText();
  const prefix = kind === "assistant" ? "mk-…" : "mf-…";
  const config = JSON.stringify(
    { mcpServers: { mercury: { type: "http", url: `${location.origin}/mcp`, headers: { Authorization: `Bearer ${prefix}` } } } },
    null,
    2,
  );
  return (
    <section className="access-block">
      <h3>{lt.mcpTitle}</h3>
      <p className="muted">{lt.mcpHint}</p>
      <details className="api-example">
        <summary>{location.origin}/mcp</summary>
        <pre>{config}</pre>
      </details>
      <h4>{lt.mcpPublicTitle}</h4>
      {code && open ? (
        <>
          <p className="muted">{lt.mcpPublicHint}</p>
          <CopyField value={`${location.origin}/mcp/${code}`} label={lt.mcpPublicTitle} />
        </>
      ) : (
        <p className="access-note">{lt.mcpPublicOff}</p>
      )}
    </section>
  );
}

function Blueprint({ orbitId, appId }: { orbitId: string; appId: string }) {
  const lt = useLaunchText();
  const { t } = useI18n();
  const [error, setError] = useState<string | null>(null);
  return (
    <section className="access-block">
      <h3>{lt.blueprintTitle}</h3>
      <p className="muted">{lt.blueprintHint}</p>
      <div className="access-actions">
        <button className="btn btn-quiet" onClick={() => launchApi.exportBlueprint(orbitId, appId).catch((e) => setError(errorText(t, e)))}>
          {lt.download}
        </button>
      </div>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
    </section>
  );
}
