import { AnimatePresence, m } from "motion/react";
import { useEffect, useMemo, useState, type FormEvent } from "react";
import { api, apiCall, type Orbit, type Provider } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { Link, navigate, setQuery, useSearch } from "../router";
import { TagChips, TagFilter, useOrbitTags } from "../tags/TagUi";
import { formatIds, knownIds, matchesTags, parseIds, tagsOf } from "../tags/tagModel";
import { AgentStudio } from "./AgentStudio";
import { agentPath, agentsApi, type AgentApp } from "./agentsApi";
import { useAgentText } from "./agentStrings";
import "./agents.css";

type Filter = "all" | "published" | "drafts" | "mine";
type Sort = "updated" | "name" | "created";

/**
 * The Agents section of an orbit. Without `agentId` it is the list (filters,
 * search, sort, create); with one it is that agent's studio, and `view` picks
 * its section (absent: Configure; access, logs, monitoring).
 *
 *   /o/{orbit}/agents                 the list
 *   /o/{orbit}/agents/{id}            Configure
 *   /o/{orbit}/agents/{id}/{view}     access | logs | monitoring
 */
export function AgentsPage(props: {
  orbit: Orbit;
  agentId?: string;
  view?: string;
  /** The orbit as logs and monitoring may see it; leave out when the role has no access. */
  insights?: Orbit;
  /** The current account, for "Created by me"; read from the server when absent. */
  accountId?: string;
  /** Providers, when the shell already has them; loaded here otherwise. */
  providers?: Provider[];
  hideTabs?: boolean;
}) {
  const { orbit, agentId, view, insights, hideTabs } = props;
  const [providers, setProviders] = useState<Provider[] | null>(props.providers ?? null);
  useEffect(() => {
    if (props.providers) setProviders(props.providers);
    else api.providers(orbit.id).then(setProviders, () => setProviders([]));
  }, [orbit.id, props.providers]);

  if (agentId) {
    return providers ? (
      <AgentStudio
        orbit={orbit}
        agentId={agentId}
        providers={providers}
        view={view}
        insights={insights}
        hideTabs={hideTabs}
        onClose={() => navigate(agentPath(orbit.id))}
      />
    ) : (
      <main className="studio" aria-busy="true" />
    );
  }
  return <AgentList orbit={orbit} accountId={props.accountId} providers={providers} />;
}

function AgentList(props: { orbit: Orbit; accountId?: string; providers: Provider[] | null }) {
  const { orbit, providers } = props;
  const { t, lang } = useI18n();
  const a = useAgentText();
  const [agents, setAgents] = useState<AgentApp[] | null>(null);
  const [me, setMe] = useState(props.accountId ?? "");
  const [filter, setFilter] = useState<Filter>("all");
  const [sort, setSort] = useState<Sort>("updated");
  const [q, setQ] = useState("");
  const [creating, setCreating] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const canEdit = orbit.role !== "viewer";
  // The tag filter lives in the address (?tags=a,b), so a link repeats the view.
  const search = useSearch();
  const { tags, loaded: tagsLoaded } = useOrbitTags(orbit.id);
  const asked = parseIds(search.get("tags"));
  const chosenTags = tagsLoaded ? knownIds(asked, tags) : asked;

  useEffect(() => {
    agentsApi.list(orbit.id).then(setAgents, (e) => {
      setError(errorText(t, e));
      setAgents([]);
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id]);
  useEffect(() => {
    if (props.accountId) {
      setMe(props.accountId);
      return;
    }
    apiCall<{ id?: string; account?: { id: string } }>("GET", "/api/v1/me").then(
      (r) => setMe(r.id ?? r.account?.id ?? ""),
      () => {},
    );
  }, [props.accountId]);

  const shown = useMemo(() => {
    const needle = q.trim().toLowerCase();
    const list = (agents ?? []).filter((x) => {
      if (filter === "published" && !x.live) return false;
      if (filter === "drafts" && x.live && !x.changed) return false;
      if (filter === "mine" && (!me || x.created_by !== me)) return false;
      if (!matchesTags(x.tag_ids, chosenTags)) return false;
      if (!needle) return true;
      const p = x.config.profile;
      return [x.name, p?.role, p?.description].some((s) => s?.toLowerCase().includes(needle));
    });
    list.sort((p, r) =>
      sort === "name"
        ? p.name.localeCompare(r.name, lang)
        : sort === "created"
          ? r.created_at.localeCompare(p.created_at)
          : r.updated_at.localeCompare(p.updated_at),
    );
    return list;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [agents, filter, sort, q, me, lang, chosenTags.join(",")]);

  const when = new Intl.DateTimeFormat(lang, { day: "numeric", month: "short" });
  const filters: [Filter, string][] = [
    ["all", a.filterAll],
    ["published", a.filterPublished],
    ["drafts", a.filterDrafts],
    ["mine", a.filterMine],
  ];

  return (
    <>
      <h2 className="app-page-title">{a.title}</h2>
      <p className="lead section-lead">{a.lead}</p>
      <div className="agent-toolbar">
        <div className="agent-filters" role="group" aria-label={a.title}>
          {filters.map(([id, label]) => (
            <button key={id} type="button" className="agent-chip" aria-pressed={filter === id} onClick={() => setFilter(id)}>
              {label}
            </button>
          ))}
        </div>
        <TagFilter tags={tags} chosen={chosenTags} onChange={(ids) => setQuery({ tags: formatIds(ids) }, { replace: true })} />
        <input className="agent-search" type="search" value={q} placeholder={a.search} aria-label={a.search} onChange={(e) => setQ(e.target.value)} />
        <select value={sort} aria-label={a.sort} onChange={(e) => setSort(e.target.value as Sort)}>
          <option value="updated">{a.sortUpdated}</option>
          <option value="name">{a.sortName}</option>
          <option value="created">{a.sortCreated}</option>
        </select>
        {canEdit && (
          <button type="button" className="btn btn-primary" onClick={() => setCreating((v) => !v)} aria-expanded={creating}>
            {a.create}
          </button>
        )}
      </div>

      {creating && canEdit && <CreateAgent orbitId={orbit.id} onCancel={() => setCreating(false)} />}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}

      {agents && agents.length === 0 && !creating && <p className="muted empty-line">{a.empty}</p>}
      {agents && agents.length > 0 && shown.length === 0 && <p className="muted empty-line">{a.nothingFound}</p>}
      <ul className="agent-cards">
        <AnimatePresence initial={false}>
          {shown.map((x) => {
            const ready = Boolean(x.config.model);
            return (
              <m.li key={x.id} layout initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }}>
                <Link className="agent-card" to={agentPath(orbit.id, x.id)}>
                  <span className="agent-icon agent-icon-lg" aria-hidden="true">
                    {x.config.profile?.icon || "🤖"}
                  </span>
                  <span className="agent-card-text">
                    <span className="agent-card-name">{x.name}</span>
                    {x.config.profile?.role && <span className="agent-card-role">{x.config.profile.role}</span>}
                    {x.config.profile?.description && <span className="muted agent-card-desc">{x.config.profile.description}</span>}
                    <span className="agent-card-meta muted">
                      {ready ? x.config.model : a.notConfigured}
                      {(x.config.agent?.skills?.length ?? 0) > 0 && ` · ${a.skillsCount(x.config.agent!.skills!.length)}`}
                      {(x.config.agent?.tools?.length ?? 0) > 0 && ` · ${a.toolsCount(x.config.agent!.tools.length)}`}
                    </span>
                    <TagChips tags={tagsOf(x, tags)} />
                  </span>
                  <span className="agent-card-side">
                    <span className={`publish-status ${x.live && !x.changed ? "is-live" : ""}`}>
                      <span className="publish-dot" aria-hidden="true" />
                      {!x.live ? a.draft : x.changed ? a.unpublished : a.published(x.live.number)}
                    </span>
                    <span className="muted assistant-row-date">{when.format(new Date(x.updated_at))}</span>
                  </span>
                </Link>
              </m.li>
            );
          })}
        </AnimatePresence>
      </ul>
      {providers && providers.length === 0 && <p className="field-hint">{t.needProviderFirst}</p>}
    </>
  );
}

function CreateAgent(props: { orbitId: string; onCancel: () => void }) {
  const { orbitId, onCancel } = props;
  const { t } = useI18n();
  const a = useAgentText();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const f = new FormData(e.currentTarget);
    const get = (k: string) => String(f.get(k) ?? "").trim();
    setBusy(true);
    setError(null);
    try {
      const x = await agentsApi.create(orbitId, { name: get("name"), role: get("role"), description: get("description"), icon: get("icon") });
      navigate(agentPath(orbitId, x.id));
    } catch (err) {
      setError(errorText(t, err));
      setBusy(false);
    }
  }

  return (
    <form className="agent-create" onSubmit={submit} noValidate>
      <div className="field-pair agent-create-top">
        <label className="field">
          <span className="field-label">{a.name}</span>
          <input name="name" maxLength={80} required autoFocus placeholder={a.namePlaceholder} />
        </label>
        <label className="field agent-create-icon">
          <span className="field-label">{a.icon}</span>
          <input name="icon" maxLength={16} placeholder="🤖" />
        </label>
      </div>
      <label className="field">
        <span className="field-label">{a.role}</span>
        <input name="role" maxLength={120} placeholder={a.rolePlaceholder} />
      </label>
      <label className="field">
        <span className="field-label">{a.description}</span>
        <textarea name="description" rows={2} maxLength={1000} placeholder={a.descriptionPlaceholder} />
      </label>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <div className="skill-buttons">
        <button className="btn btn-primary" type="submit" disabled={busy}>
          {a.createBlank}
        </button>
        <button className="btn btn-quiet" type="button" onClick={onCancel}>
          {a.cancel}
        </button>
      </div>
    </form>
  );
}
