import { AnimatePresence, m } from "motion/react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api, ApiError, type Orbit, type Provider } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { marketApi, type Catalog, type Entry, type EntryKind } from "../marketplace/client";
import { EntryDrawer, pick, useTagLabel } from "../marketplace/EntryDrawer";
import { Publications } from "../marketplace/Publications";
import { useMarketText } from "../marketplace/strings";
import type { TemplateCard } from "../templates/client";
import { useTemplateText } from "../templates/strings";
import { TemplateDrawer } from "../templates/Templates";
import "../marketplace/marketplace.css";

type Tab = "plugins" | "templates" | "mine";

const isAdmin = (o: Orbit) => o.role === "owner" || o.role === "admin";

/** True when an entry cannot be installed from its card: it asks for a key, a setting or a model. */
function needsInput(e: Entry): boolean {
  switch (e.kind) {
    case "template":
      return true;
    case "plugin":
      return (e.source.config ?? []).some((c) => c.required);
    case "mcp":
      if (e.source.transport === "stdio") return (e.source.env ?? []).length > 0;
      return !["", "none", "oauth"].includes(e.source.auth ?? "");
    case "openapi":
      return !["", "none", "oauth"].includes(e.source.auth ?? "");
    default:
      return false;
  }
}

/**
 * The marketplace: one catalog of plugins, MCP servers, APIs, templates and
 * bundles with search, filters and one-step install. The source of a thing is
 * not the person's concern: a plugin, an MCP server and a template look alike.
 */
export function Marketplace({
  orbit,
  onOpenApp,
}: {
  orbit: Orbit;
  /** Called to open an app that a template just created. */
  onOpenApp?: (kind: TemplateCard["kind"], id: string) => void;
}) {
  const x = useMarketText();
  const tx = useTemplateText();
  const { t, lang } = useI18n();
  const tagLabel = useTagLabel();
  const [tab, setTab] = useState<Tab>("plugins");
  const [query, setQuery] = useState("");
  const [typed, setTyped] = useState("");
  const [kind, setKind] = useState("");
  const [tag, setTag] = useState("");
  const [cat, setCat] = useState<Catalog | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [picked, setPicked] = useState<string | null>(null);
  const [busyId, setBusyId] = useState("");
  const [notice, setNotice] = useState<{ text: string; bad?: boolean } | null>(null);
  const [providers, setProviders] = useState<Provider[]>([]);
  const [reload, setReload] = useState(0);
  const seq = useRef(0);

  // The search box waits for a pause in typing.
  useEffect(() => {
    const id = setTimeout(() => setQuery(typed), 220);
    return () => clearTimeout(id);
  }, [typed]);

  const apiKind = tab === "templates" ? "template" : kind || "plugins";

  useEffect(() => {
    if (tab === "mine") return;
    const n = ++seq.current;
    marketApi.list(orbit.id, { kind: apiKind, tag, q: query, lang }).then(
      (r) => {
        if (n !== seq.current) return;
        setCat(r);
        setError(null);
      },
      (e) => n === seq.current && setError(errorText(t, e) || x.loadFailed),
    );
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id, tab, apiKind, tag, query, lang, reload]);

  useEffect(() => {
    api.providers(orbit.id).then(setProviders, () => setProviders([]));
  }, [orbit.id]);

  const changed = useCallback(() => setReload((n) => n + 1), []);

  function switchTab(next: Tab) {
    setTab(next);
    setKind("");
    setTag("");
    setPicked(null);
    setNotice(null);
  }

  const counts = useMemo(() => {
    const k = cat?.kinds ?? {};
    const plugins = (k.plugin ?? 0) + (k.mcp ?? 0) + (k.openapi ?? 0) + (k.bundle ?? 0);
    return { plugins, templates: k.template ?? 0 };
  }, [cat]);

  const kindOptions = (["plugin", "mcp", "openapi", "bundle"] as EntryKind[]).filter((k) => (cat?.kinds[k] ?? 0) > 0 || kind === k);

  /** The one-step install from a card, for what needs nothing more from the person. */
  async function quick(e: Entry, update: boolean) {
    setBusyId(e.id);
    setNotice(null);
    try {
      const r = await marketApi.install(orbit.id, e.id, { lang, update: update || undefined });
      const nm = r.connector?.name ?? pick(e.name, lang);
      setNotice({
        text: e.kind === "bundle" ? (r.status === "installed" ? x.doneBundle : x.donePartial) : update ? x.doneUpdated(nm) : x.doneConnector(nm),
        bad: r.status === "partial",
      });
      if (r.connector?.config.auth === "oauth") setPicked(e.id); // the drawer has the sign-in button
      changed();
    } catch (err) {
      if (err instanceof ApiError && err.code === "input_required") setPicked(e.id);
      else setNotice({ text: err instanceof ApiError && x.errors[err.code] ? x.errors[err.code] : errorText(t, err), bad: true });
    } finally {
      setBusyId("");
    }
  }

  const canQuick = (e: Entry) =>
    !needsInput(e) && (e.kind === "plugin" ? !!cat?.plugins_enabled : true) && isAdmin(orbit) && (e.kind !== "mcp" || e.source.transport !== "stdio");

  const badSources = (cat?.sources ?? []).filter((s) => s.origin === "remote");

  return (
    <div className="mp-page">
      <header className="mp-head">
        <h2>{x.title}</h2>
        <p className="muted">{x.lead}</p>
      </header>

      <div className="segmented mp-tabs" role="tablist" aria-label={x.tabsLabel}>
        {(["plugins", "templates", "mine"] as Tab[]).map((k) => (
          <button key={k} role="tab" aria-selected={tab === k} onClick={() => switchTab(k)}>
            {x.tabs[k]}
            {k !== "mine" && cat && <span className="mp-tab-count">{counts[k]}</span>}
          </button>
        ))}
      </div>

      {tab === "mine" ? (
        <Publications orbit={orbit} onChanged={changed} />
      ) : (
        <>
          <div className="mp-tools">
            <label className="field mp-search">
              <span className="sr-only">{x.search}</span>
              <input type="search" value={typed} onChange={(e) => setTyped(e.target.value)} placeholder={x.searchPlaceholder} />
            </label>
            {tab === "plugins" && kindOptions.length > 1 && (
              <div className="segmented" role="group" aria-label={x.kindFilter}>
                <button aria-selected={kind === ""} onClick={() => setKind("")}>
                  {x.allKinds}
                </button>
                {kindOptions.map((k) => (
                  <button key={k} aria-selected={kind === k} onClick={() => setKind(k)}>
                    {x.kinds[k]}
                  </button>
                ))}
              </div>
            )}
          </div>

          {cat && (cat.tags.length > 0 || tag) && (
            <div className="mp-tags" role="group" aria-label={x.tags}>
              {tag && !cat.tags.some((g) => g.tag === tag) && (
                <button className="mp-chip" aria-pressed="true" onClick={() => setTag("")}>
                  #{tagLabel(tag)}
                </button>
              )}
              {cat.tags.slice(0, 14).map((g) => (
                <button key={g.tag} className="mp-chip" aria-pressed={tag === g.tag} onClick={() => setTag(tag === g.tag ? "" : g.tag)}>
                  #{tagLabel(g.tag)}
                  <span className="mp-chip-n">{g.count}</span>
                </button>
              ))}
              {tag && (
                <button className="btn btn-quiet mp-clear" onClick={() => setTag("")}>
                  {x.clear}
                </button>
              )}
            </div>
          )}

          {badSources.map((s) =>
            s.error ? (
              <p key={s.name} className="muted mp-source" role="status">
                {s.error === "invalid" ? x.sourcesInvalid(s.name) : x.sourcesDown(s.name)}
              </p>
            ) : s.rejected > 0 ? (
              <p key={s.name} className="muted mp-source">
                {x.sourcesSkipped(s.name, s.rejected)}
              </p>
            ) : null,
          )}
          {tab === "plugins" && cat && !cat.plugins_enabled && <p className="nudge mp-source">{x.pluginsOff}</p>}

          <AnimatePresence>
            {notice && (
              <m.p
                key="notice"
                className={notice.bad ? "form-error mp-notice" : "mp-notice mp-notice-ok"}
                role={notice.bad ? "alert" : "status"}
                initial={{ opacity: 0, y: -4 }}
                animate={{ opacity: 1, y: 0 }}
                exit={{ opacity: 0 }}
                transition={{ duration: 0.15 }}
                onClick={() => setNotice(null)}
              >
                {notice.text}
              </m.p>
            )}
          </AnimatePresence>
          {error && (
            <p className="form-error" role="alert">
              {error}
            </p>
          )}
          {!cat && !error && <p className="muted">{x.loading}</p>}
          {cat && cat.data.length === 0 && (
            <p className="muted empty-line">{tab === "plugins" && !query.trim() && !tag && !kind ? x.pluginsEmpty : x.empty}</p>
          )}

          <ul className="mp-grid">
            {(cat?.data ?? []).map((e, i) => (
              <m.li
                key={e.id}
                className="mp-card"
                data-on={picked === e.id || undefined}
                initial={{ opacity: 0, y: 8 }}
                animate={{ opacity: 1, y: 0 }}
                transition={{ duration: 0.18, delay: Math.min(i, 8) * 0.02 }}
              >
                <button className="mp-card-main" onClick={() => setPicked(e.id)} aria-label={`${x.open}: ${pick(e.name, lang)}`}>
                  <span className="mp-card-top">
                    <span className="mp-kind" data-kind={e.kind}>
                      {x.kinds[e.kind]}
                    </span>
                    <span className="muted mp-origin">{e.origin === "remote" && e.index ? e.index : x.origins[e.origin]}</span>
                  </span>
                  <span className="mp-card-title">
                    {e.icon && <span aria-hidden="true">{e.icon} </span>}
                    {pick(e.name, lang)}
                  </span>
                  <span className="mp-card-text">{pick(e.description, lang)}</span>
                  <span className="muted mp-card-by">
                    {x.by(e.author)} · {x.version(e.version)}
                  </span>
                  {e.tags.length > 0 && (
                    <span className="mp-card-tags">
                      {e.tags.slice(0, 4).map((g) => (
                        <span key={g}>#{tagLabel(g)}</span>
                      ))}
                    </span>
                  )}
                </button>
                <div className="mp-card-foot">
                  {e.installed ? (
                    <span className="mp-installed-badge">
                      <span className="mp-check" aria-hidden="true" />
                      {x.installed}
                    </span>
                  ) : null}
                  {e.installed?.update_available ? (
                    <button
                      className="btn btn-primary"
                      disabled={busyId !== ""}
                      onClick={() => (e.kind !== "template" && canQuick(e) ? quick(e, true) : setPicked(e.id))}
                    >
                      {busyId === e.id ? x.updating : x.update}
                    </button>
                  ) : !e.installed || e.kind === "template" ? (
                    <button
                      className={e.installed ? "btn btn-quiet" : "btn btn-primary"}
                      disabled={busyId !== ""}
                      onClick={() => (canQuick(e) ? quick(e, false) : setPicked(e.id))}
                    >
                      {busyId === e.id ? x.installing : x.install}
                    </button>
                  ) : null}
                </div>
              </m.li>
            ))}
          </ul>
        </>
      )}

      <AnimatePresence>
        {picked &&
          tab !== "mine" &&
          (tab === "templates" ? (
            <TemplateDrawer
              key={picked}
              id={picked}
              orbit={orbit}
              providers={providers}
              x={tx}
              onClose={() => setPicked(null)}
              onOpen={(k, id) => {
                setPicked(null);
                onOpenApp?.(k, id);
              }}
              onCreated={changed}
              onDeleted={() => {
                setPicked(null);
                changed();
              }}
              errorFor={(err) => errorText(t, err)}
            />
          ) : (
            <EntryDrawer key={picked} orbit={orbit} id={picked} pluginsEnabled={!!cat?.plugins_enabled} onClose={() => setPicked(null)} onChanged={changed} />
          ))}
      </AnimatePresence>
    </div>
  );
}
