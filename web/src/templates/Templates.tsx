import { AnimatePresence, m } from "motion/react";
import { useEffect, useMemo, useState } from "react";
import { api, type Orbit, type Provider } from "../api";
import { checkVars, initialValues, VarForm, varError } from "../components/VarForm";
import { useVarText } from "../components/varStrings";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { ModelPicker } from "../pages/ModelPicker";
import { templatesApi, type TemplateCard, type TemplateDetail, type TemplateList, type UseResult } from "./client";
import { useTemplateText, type TemplateText } from "./strings";
import "./templates.css";

type Props = {
  orbit: Orbit;
  providers: Provider[];
  onClose: () => void;
  /** Called with the new app when it should be opened right away. */
  onOpen: (kind: TemplateCard["kind"], id: string) => void;
  /** Called after something was created, so the lists refresh. */
  onCreated: () => void;
  /** Shown as a page of the console instead of a sheet over it: no scrim, no close button. */
  inline?: boolean;
};

/** The template gallery: a sheet over the console (or, inline, a page) with a card grid and a preview drawer. */
export function TemplateGallery({ orbit, providers, onClose, onOpen, onCreated, inline = false }: Props) {
  const x = useTemplateText();
  const { t, lang } = useI18n();
  const [list, setList] = useState<TemplateList | null>(null);
  const [own, setOwn] = useState<TemplateCard[]>([]);
  const [reload, setReload] = useState(0);
  const [error, setError] = useState<string | null>(null);
  const [category, setCategory] = useState("");
  const [query, setQuery] = useState("");
  const [picked, setPicked] = useState<string | null>(null);

  useEffect(() => {
    templatesApi.list().then(setList, () => setError(x.loadFailed));
  }, [x.loadFailed]);

  // What people published: this orbit's own and the server's.
  useEffect(() => {
    templatesApi.mine(orbit.id).then(
      (r) => setOwn(r.data),
      () => setOwn([]),
    );
  }, [orbit.id, reload]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      // A page has nothing to close; Escape only dismisses the preview drawer.
      if (inline && !picked) return;
      e.stopPropagation();
      if (picked) setPicked(null);
      else onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [picked, onClose, inline]);

  const all = useMemo(() => [...(list?.data ?? []), ...own], [list, own]);
  const shown = useMemo(() => {
    const q = query.trim().toLowerCase();
    return all.filter((c) => {
      if (category && c.category !== category) return false;
      if (!q) return true;
      const hay = [c.title.ru, c.title.en, c.description.ru, c.description.en, ...c.tags.flatMap((g) => [g.ru, g.en]), x.kinds[c.kind]].join(" ").toLowerCase();
      return hay.includes(q);
    });
  }, [all, category, query, x.kinds]);

  const present = new Set(all.map((c) => c.category));
  const text = (v: { ru: string; en: string }) => (lang === "ru" ? v.ru : v.en) || v.ru;

  return (
    <m.div
      className={inline ? "tpl-page" : "tpl-scrim"}
      initial={inline ? false : { opacity: 0 }}
      animate={{ opacity: 1 }}
      exit={{ opacity: 0 }}
      transition={{ duration: 0.15 }}
      onMouseDown={(e) => !inline && e.target === e.currentTarget && onClose()}
    >
      <m.div
        className="tpl-sheet"
        role={inline ? undefined : "dialog"}
        aria-modal={inline ? undefined : "true"}
        aria-labelledby="tpl-title"
        initial={inline ? false : { opacity: 0, y: 16 }}
        animate={{ opacity: 1, y: 0 }}
        exit={{ opacity: 0, y: 12 }}
        transition={{ duration: 0.2, ease: "easeOut" }}
      >
        <header className="tpl-head">
          <div>
            <h2 id="tpl-title">{x.title}</h2>
            <p className="muted">{x.lead}</p>
          </div>
          {!inline && (
            <button className="btn-icon" onClick={onClose} aria-label={x.close}>
              <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true">
                <path d="M4 4l10 10M14 4L4 14" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
              </svg>
            </button>
          )}
        </header>

        <div className="tpl-tools">
          <label className="field tpl-search">
            <span className="sr-only">{x.search}</span>
            <input type="search" value={query} onChange={(e) => setQuery(e.target.value)} placeholder={x.searchPlaceholder} autoFocus={!inline} />
          </label>
          <div className="segmented" role="group" aria-label={x.title}>
            <button aria-selected={category === ""} onClick={() => setCategory("")}>
              {x.all}
            </button>
            {(list?.categories ?? []).filter((c) => present.has(c)).map((c) => (
              <button key={c} aria-selected={category === c} onClick={() => setCategory(c)}>
                {x.categories[c] ?? c}
              </button>
            ))}
          </div>
        </div>

        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
        {list?.remote.enabled && (
          <p className="muted tpl-remote">{list.remote.error ? x.remoteDown : x.remote(list.remote.count ?? 0)}</p>
        )}

        {list && shown.length === 0 && <p className="muted empty-line">{x.empty}</p>}
        {(["orbit", "instance", "builtin"] as const).map((scope) => {
          const cards = shown.filter((c) => (scope === "builtin" ? c.scope !== "orbit" && c.scope !== "instance" : c.scope === scope));
          if (cards.length === 0) return null;
          return (
            <section key={scope} className="tpl-section" aria-label={x.sections[scope]}>
              <h3 className="tpl-section-title">
                {x.sections[scope]}
                <span className="muted tpl-section-count">{cards.length}</span>
              </h3>
              {x.sectionHints[scope] && <p className="muted tpl-section-hint">{x.sectionHints[scope]}</p>}
              <ul className="tpl-grid">
                {cards.map((c) => (
                  <li key={c.id}>
                    <button className="tpl-card" data-on={picked === c.id || undefined} onClick={() => setPicked(c.id)}>
                      <span className="tpl-card-top">
                        <span className="tpl-kind" data-kind={c.kind}>
                          {x.kinds[c.kind]}
                        </span>
                        <span className="muted tpl-cat">{x.categories[c.category] ?? c.category}</span>
                      </span>
                      <span className="tpl-card-title">
                        {c.icon && <span aria-hidden="true">{c.icon} </span>}
                        {text(c.title)}
                      </span>
                      <span className="tpl-card-text">{text(c.description)}</span>
                      {c.author && <span className="muted tpl-card-by">{x.by(c.author.name, c.version ?? 1)}</span>}
                      <span className="tpl-needs">
                        {c.needs.length === 0 ? (
                          <span className="tpl-need">{x.needsNone}</span>
                        ) : (
                          c.needs.map((n) => (
                            <span key={n} className="tpl-need">
                              {x.needs[n] ?? n}
                            </span>
                          ))
                        )}
                      </span>
                    </button>
                  </li>
                ))}
              </ul>
            </section>
          );
        })}

      </m.div>
      <AnimatePresence>
        {picked && (
          <Drawer
            key={picked}
            id={picked}
            orbit={orbit}
            providers={providers}
            x={x}
            onClose={() => setPicked(null)}
            onOpen={onOpen}
            onCreated={onCreated}
            onDeleted={() => {
              setPicked(null);
              setReload((n) => n + 1);
            }}
            errorFor={(e) => errorText(t, e)}
          />
        )}
      </AnimatePresence>
    </m.div>
  );
}

function Drawer(props: {
  id: string;
  orbit: Orbit;
  providers: Provider[];
  x: TemplateText;
  onClose: () => void;
  onOpen: Props["onOpen"];
  onCreated: () => void;
  onDeleted: () => void;
  errorFor: (e: unknown) => string;
}) {
  const { id, orbit, providers, x, onClose, onOpen, onCreated, onDeleted, errorFor } = props;
  const vx = useVarText();
  const [typed, setTyped] = useState<Record<string, string>>({});
  const [varErrors, setVarErrors] = useState<Record<string, string>>({});
  const { lang } = useI18n();
  const [d, setD] = useState<TemplateDetail | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [cred, setCred] = useState("");
  const [model, setModel] = useState("");
  const [embCred, setEmbCred] = useState("");
  const [embModel, setEmbModel] = useState("");
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<UseResult | null>(null);

  useEffect(() => {
    let live = true;
    templatesApi.getIn(orbit.id, id, lang).then(
      (v) => live && setD(v),
      (e) => live && setError(errorFor(e)),
    );
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id, lang]);

  // Start from the orbit's default model, when it has one.
  useEffect(() => {
    api.settings(orbit.id).then(
      (s) => {
        if (s.default_credential_id && providers.some((p) => p.id === s.default_credential_id)) {
          setCred((c) => c || s.default_credential_id);
          setModel((v) => v || s.default_model);
        }
      },
      () => undefined,
    );
  }, [orbit.id, providers]);

  const text = (v: { ru: string; en: string }) => (lang === "ru" ? v.ru : v.en) || v.ru;
  const tags = (d?.tags ?? []).map((g) => (lang === "ru" ? g.ru || g.en : g.en)).filter(Boolean);
  const canUse = orbit.role !== "viewer";
  const needsChat = d?.needs.includes("chat_model") ?? false;
  const needsEmb = d?.needs.includes("embedding_model") ?? false;
  const ready = d !== null && canUse && (!needsChat || (cred !== "" && model !== ""));

  const asks = d?.inputs ?? [];
  const values = { ...initialValues(asks), ...typed };

  async function remove() {
    if (!d || !window.confirm(x.confirmDelete)) return;
    setBusy(true);
    setError(null);
    try {
      await templatesApi.remove(orbit.id, d.id);
      onDeleted();
    } catch (e) {
      setError(errorFor(e));
      setBusy(false);
    }
  }

  async function use() {
    if (!d) return;
    const problems = checkVars(asks, values, vx);
    setVarErrors(problems);
    if (Object.keys(problems).length > 0) return;
    setBusy(true);
    setError(null);
    try {
      const r = await templatesApi.use(orbit.id, d.id, {
        credential_id: cred || undefined,
        model: model || undefined,
        embedding_credential_id: embModel ? embCred || undefined : undefined,
        embedding_model: embCred && embModel ? embModel : undefined,
        name: name.trim() || undefined,
        inputs: asks.length > 0 ? values : undefined,
        lang,
      });
      onCreated();
      if (r.setup.length === 0 && !(r.warnings ?? []).length) onOpen(r.kind, r.id);
      else setResult(r);
    } catch (e) {
      const bad = varError(e, vx);
      if (bad) setVarErrors({ [bad.field]: bad.text });
      else setError(errorFor(e));
    } finally {
      setBusy(false);
    }
  }

  return (
    <m.aside
      className="tpl-drawer"
      aria-label={d ? text(d.title) : x.title}
      initial={{ x: 40, opacity: 0 }}
      animate={{ x: 0, opacity: 1 }}
      exit={{ x: 40, opacity: 0 }}
      transition={{ duration: 0.2, ease: "easeOut" }}
    >
      <div className="tpl-drawer-head">
        <span className="tpl-kind" data-kind={d?.kind}>
          {d ? x.kinds[d.kind] : ""}
        </span>
        <button className="btn-icon" onClick={onClose} aria-label={x.close}>
          <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true">
            <path d="M4 4l10 10M14 4L4 14" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
          </svg>
        </button>
      </div>
      {!d && !error && <p className="muted">…</p>}
      {d && (
        <div className="tpl-drawer-body">
          <h3>
            {d.icon && <span aria-hidden="true">{d.icon} </span>}
            {text(d.title)}
          </h3>
          <p>{text(d.description)}</p>
          {d.author && <p className="muted">{x.by(d.author.name, d.version ?? 1)}</p>}
          {tags.length > 0 && (
            <p className="tpl-tags">
              {tags.map((g) => (
                <span key={g}>{g}</span>
              ))}
            </p>
          )}

          <h4>{x.requires}</h4>
          <ul className="tpl-list">
            {d.needs.length === 0 ? <li>{x.needsNone}</li> : d.needs.map((n) => <li key={n}>{x.needs[n] ?? n}</li>)}
          </ul>
          {d.setup && d.setup.length > 0 && (
            <>
              <h4>{x.afterwards}</h4>
              <ul className="tpl-list">
                {d.setup.map((s) => (
                  <li key={s.code}>{text(s.text)}</li>
                ))}
              </ul>
            </>
          )}

          {d.preview.inputs && d.preview.inputs.length > 0 && (
            <>
              <h4>{x.asks}</h4>
              <ul className="tpl-list">
                {d.preview.inputs.map((f) => (
                  <li key={f.name}>
                    {f.label || f.name}
                    {f.required && <span className="muted">, {x.required}</span>}
                  </li>
                ))}
              </ul>
            </>
          )}
          {d.preview.steps && d.preview.steps.length > 0 && (
            <>
              <h4>{x.steps}</h4>
              <ol className="tpl-steps">
                {d.preview.steps.map((s) => (
                  <li key={s.id} data-inner={s.parent ? "" : undefined}>
                    <span className="tpl-step-type">{x.stepTypes[s.type] ?? s.type}</span>
                    <span>{s.title || s.id}</span>
                    {s.parent && <span className="muted">{x.inLoop}</span>}
                  </li>
                ))}
              </ol>
            </>
          )}
          {d.preview.settings && <Settings s={d.preview.settings} x={x} />}

          <h4>{x.useTitle}</h4>
          {result ? (
            <div className="tpl-result" role="status">
              <p>{x.done(result.name)}</p>
              <p className="muted">{x.todo}</p>
              <ul className="tpl-list">
                {result.setup.map((s, i) => (
                  <li key={i}>{s.message}</li>
                ))}
              </ul>
              {(result.warnings ?? []).length > 0 && (
                <>
                  <p className="muted">{x.notMatched}</p>
                  <ul className="tpl-list">
                    {(result.warnings ?? []).map((w, i) => (
                      <li key={i}>{w.matched_name ? x.matchedInstead(w.name, w.matched_name) : w.message ? `${w.name}: ${w.message}` : w.name}</li>
                    ))}
                  </ul>
                </>
              )}
              <button className="btn btn-primary" onClick={() => onOpen(result.kind, result.id)}>
                {x.openIt}
              </button>
            </div>
          ) : !canUse ? (
            <p className="muted">{x.viewerOnly}</p>
          ) : (
            <form
              className="tpl-form"
              onSubmit={(e) => {
                e.preventDefault();
                if (ready && !busy) use();
              }}
            >
              {asks.length > 0 && (
                <fieldset className="tpl-model">
                  <legend className="field-label">{x.inputsTitle}</legend>
                  <VarForm
                    specs={asks}
                    values={values}
                    errors={varErrors}
                    onChange={(v) => {
                      setTyped(v);
                      setVarErrors({});
                    }}
                  />
                </fieldset>
              )}
              <label className="field">
                <span className="field-label">{x.name}</span>
                <input value={name} maxLength={80} onChange={(e) => setName(e.target.value)} placeholder={x.namePlaceholder} />
              </label>
              {needsChat &&
                (providers.length === 0 ? (
                  <p className="nudge">{x.noProviders}</p>
                ) : (
                  <fieldset className="tpl-model">
                    <legend className="field-label">{x.chatModel}</legend>
                    <ModelPicker
                      orbitId={orbit.id}
                      providers={providers}
                      credentialId={cred}
                      model={model}
                      onChange={(c, v) => (setCred(c), setModel(v))}
                    />
                  </fieldset>
                ))}
              {needsEmb && providers.length > 0 && (
                <fieldset className="tpl-model">
                  <legend className="field-label">{x.embeddingModel}</legend>
                  <ModelPicker
                    orbitId={orbit.id}
                    providers={providers}
                    credentialId={embCred}
                    model={embModel}
                    onChange={(c, v) => (setEmbCred(c), setEmbModel(v))}
                  />
                  <span className="field-hint">{x.embeddingHint}</span>
                </fieldset>
              )}
              <button className="btn btn-primary" type="submit" disabled={!ready || busy}>
                {busy ? x.using : x.use}
              </button>
            </form>
          )}
          {d.can_delete && (
            <button className="btn btn-quiet tpl-delete" disabled={busy} onClick={remove}>
              {busy ? x.deleting : x.deleteIt}
            </button>
          )}
          {error && (
            <p className="form-error" role="alert">
              {error}
            </p>
          )}
        </div>
      )}
      {!d && error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
    </m.aside>
  );
}

function Settings({ s, x }: { s: NonNullable<TemplateDetail["preview"]["settings"]>; x: TemplateText }) {
  return (
    <>
      <h4>{x.settings}</h4>
      <dl className="tpl-settings">
        {s.prompt && (
          <>
            <dt>{x.prompt}</dt>
            <dd className="tpl-prompt">{s.prompt}</dd>
          </>
        )}
        {s.greeting && (
          <>
            <dt>{x.greeting}</dt>
            <dd>{s.greeting}</dd>
          </>
        )}
        {s.strict && (
          <>
            <dt>{x.strict}</dt>
            <dd>✓</dd>
          </>
        )}
        {s.tools && s.tools.length > 0 && (
          <>
            <dt>{x.tools}</dt>
            <dd>{s.tools.join(", ")}</dd>
          </>
        )}
        {s.starters && s.starters.length > 0 && (
          <>
            <dt>{x.starters}</dt>
            <dd>{s.starters.join(" · ")}</dd>
          </>
        )}
      </dl>
    </>
  );
}

/** The preview drawer of a template with its "use" form; the marketplace shows it for template entries. */
export { Drawer as TemplateDrawer };
