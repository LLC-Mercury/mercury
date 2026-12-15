import { AnimatePresence, m } from "motion/react";
import { useEffect, useState, type FormEvent } from "react";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { CopyField } from "../pages/Access";
import { accentColor, accents, launchApi, type Annotation, type AppKind, type Site } from "./client";
import { useLaunchText } from "./strings";

type Props = {
  orbitId: string;
  appId: string;
  kind: AppKind;
  canEdit: boolean;
  /** The public code, when the link is on. */
  code?: string;
  appName: string;
};

/**
 * SitePanel sets how an app's public page looks and who may open it, and
 * hands out the ways to reach it: the website widget, MCP and a blueprint.
 */
export function SitePanel({ orbitId, appId, kind, canEdit, code, appName }: Props) {
  const lt = useLaunchText();
  const { t } = useI18n();
  const [site, setSite] = useState<Site | null>(null);
  const [saved, setSaved] = useState<Site | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [flash, setFlash] = useState(false);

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
  const chat = kind !== "flow";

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

          {kind === "assistant" && (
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
              {kind === "assistant" && site.interface === "chat" && (
                <Check checked={site.follow_ups} onChange={(v) => set({ follow_ups: v })} label={lt.followUps} hint={lt.followUpsHint} />
              )}
              <Check checked={site.read_aloud} onChange={(v) => set({ read_aloud: v })} label={lt.readAloud} hint={lt.readAloudHint} />
              <Check checked={site.branding} onChange={(v) => set({ branding: v })} label={lt.branding} />
            </div>
          </div>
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

      {kind === "assistant" && (
        <ReadyAnswers orbitId={orbitId} appId={appId} canEdit={canEdit} site={saved ?? site} onSite={(s) => (setSite(s), setSaved(s))} />
      )}

      <Embed code={code} accent={site.accent} kind={kind} />
      <Mcp kind={kind} />
      <Blueprint orbitId={orbitId} appId={appId} />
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
function ReadyAnswers({ orbitId, appId, canEdit, site, onSite }: { orbitId: string; appId: string; canEdit: boolean; site: Site; onSite: (s: Site) => void }) {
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
        </>
      ) : (
        <p className="access-note">{lt.embedNeedsLink}</p>
      )}
    </section>
  );
}

function Mcp({ kind }: { kind: AppKind }) {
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
