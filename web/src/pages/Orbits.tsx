import { lazy, Suspense, useEffect, useState, type ReactNode } from "react";
import {
  type Area,
  api,
  streamOrbit,
  type Account,
  type Assistant,
  type Invite,
  type Connector,
  type Flow,
  type Library,
  type Member,
  type Orbit,
  type Provider,
} from "../api";
import { AssistantStudio } from "./AssistantStudio";
import { AgentsPage } from "../agents/AgentsPage";
import { AgentStrategies } from "../agents/AgentStrategies";
import { SkillsPage } from "../agents/SkillsManager";
import { TextGenStudio } from "../textgen/TextGenStudio";
import { Connectors } from "./Connectors";
import { Home } from "./Home";
import { Integrations, type IntegrationSection } from "./Integrations";
import { Libraries } from "./Libraries";
import { LibraryPage } from "./LibraryPage";
import { Marketplace } from "./Marketplace";
import { FileScan } from "../security/FileScan";
import { DataSources } from "./DataSources";
import { PluginPermissions } from "../plugins/PluginPermissions";
import { PluginDebugging } from "../plugins/PluginDebugging";
import { PluginEndpoints } from "../plugins/PluginEndpoints";
import { SnippetsPage } from "./SnippetsPage";
import { Providers } from "./Providers";
import { SettingsDialog } from "./SettingsDialog";
import { Studio } from "./Studio";
import { TriggersOverview } from "./TriggersOverview";
import { PlanChip } from "../billing/PlanChip";
import { GettingStarted } from "../onboarding/GettingStarted";
import { useOrbitPermissions, type OrbitPermissions } from "./permissions";
import { Shell, type NavItem, type ShellUser, type WebApp } from "../shell/Shell";
import { CreateOrbit, OrbitSwitcher } from "../shell/OrbitSwitcher";
import { useShellText } from "../shell/shellStrings";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { MercuryMark } from "../components/MercuryMark";
import { useAccountText } from "./accountStrings";
import { appPath, navigate, orbitPath, integrationsPath, setQuery, useRoute, useSearch, useTitle, type OrbitRoute, type Tab } from "../router";
import { NotFound } from "../router/NotFound";
import "./console.css";

// The flow editor and its canvas library load only when a flow is opened.
const FlowEditor = lazy(() => import("../flow/FlowEditor"));

// Providers per orbit, kept from the last load so an item page opens without waiting for them.
const providersSeen = new Map<string, Provider[]>();

export function Orbits({ account, shell, notice }: { account: Account; shell: ShellUser; notice?: ReactNode }) {
  const { t } = useI18n();
  const [version, setVersion] = useState<string | undefined>(undefined);
  useEffect(() => {
    api.meta().then((m) => setVersion(m.version || undefined), () => undefined);
  }, []);
  const route = useRoute();
  const [orbits, setOrbits] = useState<Orbit[] | null>(null);
  const [error, setError] = useState<string | null>(null);

  const reload = () =>
    api
      .orbits()
      .then(setOrbits)
      .catch((e) => setError(errorText(t, e)));

  useEffect(() => {
    reload();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // "/" shows the first orbit; /o/{id}/... shows that one, if the person is in it.
  const wanted = route.kind === "orbit" ? route.orbit : (orbits?.[0]?.id ?? null);
  const current = orbits?.find((o) => o.id === wanted) ?? null;
  const missingOrbit = route.kind === "orbit" && orbits !== null && !current;
  const created = (o: Orbit) => setOrbits((list) => [...(list ?? []), o]);

  if (current) {
    // Keyed by orbit so each orbit starts with its own data and live stream.
    return (
      <OrbitWorkspace
        key={current.id}
        orbit={current}
        orbits={orbits}
        account={account}
        shell={shell}
        version={version}
        notice={notice}
        route={route.kind === "orbit" ? route : undefined}
        onCreated={created}
        onLeft={() => {
          navigate("/", { replace: true });
          reload();
        }}
        onRoleChanged={reload}
      />
    );
  }

  return (
    <Shell user={shell} items={[]} version={version} switcher={(rail) => <OrbitSwitcher orbits={orbits} current={null} rail={rail} onCreated={created} />}>
      {notice}
      <FirstRun orbits={orbits} missing={missingOrbit} error={error} onCreated={created} />
    </Shell>
  );
}

/** No orbit to show: still loading, first run, or a link to an orbit the person is not in. */
function FirstRun(props: { orbits: Orbit[] | null; missing: boolean; error: string | null; onCreated: (o: Orbit) => void }) {
  const { orbits, missing, error, onCreated } = props;
  const { t } = useI18n();
  const at = useAccountText();
  const [creating, setCreating] = useState(false);
  useTitle(t.orbits);
  return (
    <main className="shell-page" aria-labelledby="orbits-title">
      <h1 id="orbits-title">{t.orbits}</h1>
      <p className="lead">{t.orbitsLead}</p>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {missing && <NotFound what="orbit" />}
      {orbits?.length === 0 && <p className="muted">{at.noOrbits}</p>}
      {orbits &&
        (creating ? (
          <CreateOrbit
            onCancel={() => setCreating(false)}
            onCreated={(o) => {
              onCreated(o);
              navigate(orbitPath(o.id));
              setCreating(false);
            }}
          />
        ) : (
          <button className="btn btn-quiet" style={{ marginTop: 16 }} onClick={() => setCreating(true)}>
            {t.newOrbit}
          </button>
        ))}
    </main>
  );
}

/** Which kind of app an id is. The lists tell it; an app that is not in them yet (just made) is asked for. */
function useAppKind(orbitId: string, id: string, assistants: Assistant[], flows: Flow[], listsLoaded: boolean): "assistant" | "flow" | "none" | null {
  const known = assistants.some((a) => a.id === id) ? "assistant" : flows.some((f) => f.id === id) ? "flow" : null;
  const [asked, setAsked] = useState<{ id: string; kind: "assistant" | "flow" | "none" } | null>(null);
  useEffect(() => {
    // Until both lists have answered, the app may simply not be in them yet: asking now would
    // only make a failed request (a 404 in the console) for a flow opened by its address.
    if (known || !id || !listsLoaded) return;
    let live = true;
    api.assistant(orbitId, id).then(
      () => live && setAsked({ id, kind: "assistant" }),
      () =>
        api.flow(orbitId, id).then(
          () => live && setAsked({ id, kind: "flow" }),
          () => live && setAsked({ id, kind: "none" }),
        ),
    );
    return () => {
      live = false;
    };
  }, [orbitId, id, known, listsLoaded]);
  return known ?? (asked?.id === id ? asked.kind : null);
}

/** An assistant, a flow or a knowledge base opened on a page of its own. */
function ItemPage(props: { orbit: Orbit; perms: OrbitPermissions; route: OrbitRoute; assistants: Assistant[]; flows: Flow[]; listsLoaded: boolean }) {
  const { orbit, perms, route, assistants, flows, listsLoaded } = props;
  const item = route.item!;
  const isApp = route.tab === "apps";
  const kind = useAppKind(orbit.id, isApp ? item : "", isApp ? assistants : [], isApp ? flows : [], listsLoaded);
  const area: Area = !isApp ? "libraries" : kind === "flow" ? "flows" : "assistants";
  const [providers, setProviders] = useState<Provider[] | null>(() => providersSeen.get(orbit.id) ?? null);
  useEffect(() => {
    api
      .providers(orbit.id)
      .then((p) => (providersSeen.set(orbit.id, p), setProviders(p)))
      .catch(() => setProviders((p) => p ?? []));
  }, [orbit.id]);
  const close = () => navigate(isApp ? orbitPath(orbit.id, "studio") : orbitPath(orbit.id, "knowledge"));
  // Logs and metrics of an app follow the same area as the orbit's analytics.
  const insights = perms.can("launch") ? perms.orbitFor(orbit, "launch") : undefined;

  const splash = (
    <div className="splash" aria-busy="true">
      <MercuryMark size={72} />
    </div>
  );
  if (isApp && kind === "none") {
    return (
      <main className="shell-page">
        <NotFound what="tab" back={orbitPath(orbit.id, "studio")} />
      </main>
    );
  }
  if (!perms.can(area) && !(isApp && kind === null)) {
    return (
      <main className="shell-page">
        <NotFound what="tab" back={orbitPath(orbit.id)} />
      </main>
    );
  }
  if (!providers || (isApp && kind === null)) return splash;
  const o = perms.orbitFor(orbit, area);
  if (!isApp) return <LibraryPage orbit={o} libraryId={item} providers={providers} view={route.view} onClose={close} />;
  if (kind === "flow") {
    return (
      <Suspense fallback={splash}>
        <FlowEditor orbit={o} flowId={item} providers={providers} view={route.view} insights={insights} onClose={close} />
      </Suspense>
    );
  }
  return <AssistantStudio orbit={o} assistantId={item} providers={providers} view={route.view} insights={insights} onClose={close} />;
}

/** Data for one orbit, loaded once and shared by the sidebar and the open page. */
function OrbitWorkspace(props: {
  orbit: Orbit;
  orbits: Orbit[] | null;
  account: Account;
  shell: ShellUser;
  version?: string;
  notice?: ReactNode;
  onCreated: (o: Orbit) => void;
  onLeft: () => void;
  onRoleChanged: () => void;
  /** Absent on "/", where the first orbit is shown on its home page. */
  route?: OrbitRoute;
}) {
  const { orbit, orbits, account, shell, version, notice, onCreated, onLeft, onRoleChanged, route } = props;
  const perms = useOrbitPermissions(orbit.id);
  const openApp = (id: string) => navigate(appPath(orbit.id, id));
  const st = useShellText();
  const search = useSearch();
  const settingsTab = search.get("settings");
  const [members, setMembers] = useState<Member[]>([]);
  const [invites, setInvites] = useState<Invite[]>([]);
  const [providers, setProviders] = useState<Provider[]>([]);
  const [providersLoaded, setProvidersLoaded] = useState(false);
  const [assistants, setAssistants] = useState<Assistant[]>([]);
  const [libraries, setLibraries] = useState<Library[]>([]);
  const [connectors, setConnectors] = useState<Connector[]>([]);
  const [flows, setFlows] = useState<Flow[]>([]);
  const [assistantsLoaded, setAssistantsLoaded] = useState(false);
  const [flowsLoaded, setFlowsLoaded] = useState(false);
  const [live, setLive] = useState(false);
  const canSeeInvites = orbit.role === "owner" || orbit.role === "admin";

  const loadMembers = () => {
    api
      .members(orbit.id)
      .then(setMembers)
      .catch(() => setMembers([]));
    if (canSeeInvites)
      api
        .invites(orbit.id)
        .then(setInvites)
        .catch(() => setInvites([]));
    else setInvites([]);
  };
  const loadProviders = () =>
    api
      .providers(orbit.id)
      .then((p) => (providersSeen.set(orbit.id, p), setProviders(p)))
      .catch(() => setProviders([]))
      .finally(() => setProvidersLoaded(true));
  const loadAssistants = () =>
    api
      .assistants(orbit.id)
      .then(setAssistants)
      .catch(() => setAssistants([]))
      .finally(() => setAssistantsLoaded(true));

  const loadLibraries = () =>
    api
      .libraries(orbit.id)
      .then(setLibraries)
      .catch(() => setLibraries([]));

  const loadFlows = () =>
    api
      .flows(orbit.id)
      .then(setFlows)
      .catch(() => setFlows([]))
      .finally(() => setFlowsLoaded(true));

  const loadConnectors = () =>
    api
      .connectors(orbit.id)
      .then(setConnectors)
      .catch(() => setConnectors([]));

  useEffect(() => {
    loadMembers();
    loadProviders();
    loadAssistants();
    loadLibraries();
    loadConnectors();
    loadFlows();
    const stop = streamOrbit(
      orbit.id,
      (type, data) => {
        const about = (data as { account_id?: string } | null)?.account_id;
        if (type === "orbit.deleted") return onLeft();
        if (type === "orbit.updated") onRoleChanged();
        if (about === account.id && type === "member.removed") return onLeft();
        if (about === account.id && type === "member.updated") onRoleChanged();
        if (type === "role.updated" || type === "member.updated") perms.reload();
        if (
          type === "reset" ||
          type.startsWith("member.") ||
          type.startsWith("invite.")
        )
          loadMembers();
        if (type === "reset" || type.startsWith("provider.")) loadProviders();
        if (type === "reset" || type.startsWith("assistant.")) loadAssistants();
        if (type === "reset" || type.startsWith("connector.")) loadConnectors();
        if (type === "reset" || type.startsWith("flow.")) loadFlows();
        if (
          type === "reset" ||
          type.startsWith("library.") ||
          type === "document.deleted" ||
          (type === "document.updated" &&
            ["ready", "error", "queued"].includes(
              (data as { status?: string } | null)?.status ?? "",
            ))
        )
          loadLibraries();
      },
      setLive,
    );
    return stop;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id, orbit.role]);

  // The main menu. A custom role may take whole areas away (`areas`: any of them opens the
  // section); the server refuses them too, this only decides what is shown.
  type Section = { id: Tab; label: string; icon: NavItem["icon"]; count: number; areas: Area[] };
  // Agents are assistants of their own kind and have a section of their own.
  const agentCount = assistants.filter((a) => (a.config as { kind?: string }).kind === "agent").length;
  const sections: Section[] = [
    { id: "home", label: st.navHome, icon: "home", count: 0, areas: [] },
    { id: "studio", label: st.navStudio, icon: "studio", count: assistants.length - agentCount + flows.length, areas: ["assistants", "flows"] },
    { id: "agents", label: st.navAgents, icon: "agents", count: agentCount, areas: ["assistants"] },
    { id: "knowledge", label: st.navKnowledge, icon: "libraries", count: libraries.length, areas: ["libraries"] },
    { id: "integrations", label: st.navIntegrations, icon: "integrations", count: 0, areas: ["settings", "tools", "flows"] },
    // Templates make assistants and flows, so either area opens them.
    { id: "marketplace", label: st.navMarketplace, icon: "marketplace", count: 0, areas: ["assistants", "flows"] },
  ];
  const visible = sections.filter((s) => s.areas.length === 0 || s.areas.some((a) => perms.can(a)));
  const items: NavItem[] = visible.map((s) => ({ id: s.id, to: orbitPath(orbit.id, s.id), label: s.label, icon: s.icon, count: s.count }));

  // /o/{orbit} is the home page. An app or a knowledge base opens on a page of its own.
  const tab: Tab = route?.tab ?? "home";
  const isItem = !!route?.item && (tab === "apps" || tab === "knowledge" || ((tab === "agents" || tab === "text-generators") && perms.can("assistants")));
  const navTab: Tab = tab === "apps" || tab === "snippets" || tab === "text-generators" ? "studio" : tab;
  const tabAllowed = tab === "apps" || (tab === "snippets" ? perms.can("flows") : tab === "text-generators" ? perms.can("assistants") : visible.some((s) => s.id === tab));
  const tabLabel = sections.find((s) => s.id === navTab)?.label;
  const panel = (area: Area): Orbit => perms.orbitFor(orbit, area);
  const firstFlowOrAssistant = perms.can("assistants") ? "assistants" : "flows";

  const refreshApps = () => (loadAssistants(), loadFlows(), loadLibraries());

  // Sections of Integrations; a new one is one more entry (and its id in INTEGRATION_SUBS).
  const integrationSections: IntegrationSection[] = [
    {
      id: "providers",
      label: st.subProviders,
      icon: "providers",
      visible: perms.can("settings"),
      render: () => <Providers orbit={panel("settings")} providers={providers} onChanged={loadProviders} />,
    },
    {
      id: "tools",
      label: st.subTools,
      icon: "tools",
      visible: perms.can("tools"),
      render: () => <Connectors orbit={panel("tools")} connectors={connectors} onChanged={loadConnectors} />,
    },
    {
      id: "triggers",
      label: st.subTriggers,
      icon: "bolt",
      visible: perms.can("flows"),
      render: () => <TriggersOverview orbit={panel("flows")} flows={flows} />,
    },
    {
      id: "sources",
      label: st.subSources,
      icon: "libraries",
      visible: perms.can("settings"),
      render: () => <DataSources orbit={panel("settings")} />,
    },
    {
      id: "skills",
      label: st.subSkills,
      icon: "agents",
      visible: perms.can("assistants"),
      render: () => <SkillsPage orbit={panel("assistants")} />,
    },
    {
      id: "strategies",
      label: st.subStrategies,
      icon: "code",
      visible: perms.can("assistants"),
      render: () => <AgentStrategies />,
    },
    {
      id: "plugin-permissions",
      label: st.subPluginPerms,
      icon: "key",
      visible: perms.can("settings"),
      render: () => <PluginPermissions orbit={panel("settings")} />,
    },
    {
      id: "plugin-debug",
      label: st.subPluginDebug,
      icon: "code",
      visible: perms.can("settings"),
      render: () => <PluginDebugging orbit={panel("settings")} />,
    },
    {
      id: "plugin-endpoints",
      label: st.subPluginEndpoints,
      icon: "link",
      visible: perms.can("settings"),
      render: () => <PluginEndpoints orbit={panel("settings")} onOpenPolicies={() => setQuery({ settings: "ip" })} />,
    },
    {
      id: "filescan",
      label: st.subFileScan,
      icon: "file",
      visible: perms.can("settings"),
      render: () => <FileScan orbit={panel("settings")} />,
    },
  ];

  const webApps: WebApp[] = [
    ...assistants.filter((a) => a.public.enabled && a.public.code).map((a) => ({ id: a.id, name: a.name, url: `/c/${a.public.code}` })),
    ...flows.filter((f) => f.public?.enabled && f.public.code).map((f) => ({ id: f.id, name: f.name, url: `/c/${f.public!.code}` })),
  ];

  const wide = tab === "home" || tab === "marketplace" || tab === "integrations";

  return (
    <Shell
      user={shell}
      items={items}
      activeId={tabAllowed ? navTab : undefined}
      webApps={webApps}
      version={version}
      switcher={(rail) => (
        <OrbitSwitcher
          orbits={orbits}
          current={orbit}
          rail={rail}
          onCreated={onCreated}
          canInvite={canSeeInvites}
          beside={perms.can("settings") ? <PlanChip orbit={orbit} /> : undefined}
        />
      )}
      title={tabAllowed ? tabLabel : undefined}
      crumb={orbit.name}
      live={live}
      itemMode={isItem}
      aside={orbit.role !== "viewer" ? <GettingStarted orbit={orbit} refreshKey={`${assistants.length}.${flows.length}.${libraries.length}.${providers.length}`} /> : undefined}
    >
      {notice}
      {/* Editors set their own page titles; the sections set theirs here. */}
      {!isItem && <PageTitle value={tabAllowed && tabLabel ? `${tabLabel} - ${orbit.name}` : orbit.name} />}
      {isItem && tab === "agents" ? (
        <AgentsPage
          orbit={panel("assistants")}
          agentId={route!.item}
          view={route!.view}
          insights={perms.can("launch") ? perms.orbitFor(orbit, "launch") : undefined}
          accountId={account.id}
          providers={providers}
        />
      ) : isItem && tab === "text-generators" ? (
        <TextGenStudio
          orbit={panel("assistants")}
          appId={route!.item!}
          view={route!.view}
          insights={perms.can("launch") ? perms.orbitFor(orbit, "launch") : undefined}
          providers={providers}
          onClose={() => navigate(orbitPath(orbit.id, "studio"))}
        />
      ) : isItem ? (
        <ItemPage orbit={orbit} perms={perms} route={route!} assistants={assistants} flows={flows} listsLoaded={assistantsLoaded && flowsLoaded} />
      ) : (
        <main className={wide ? "shell-page is-wide" : "shell-page"} aria-live="polite">
          {!tabAllowed && <NotFound what="tab" back={visible[0] ? orbitPath(orbit.id, visible[0].id) : undefined} />}
          {tabAllowed && tab === "home" && (
            <Home
              orbit={panel(firstFlowOrAssistant)}
              account={account}
              assistants={assistants}
              flows={flows}
              providers={providers}
              canTemplates={perms.can("assistants") || perms.can("flows")}
              onOpen={openApp}
              onCreated={refreshApps}
            />
          )}
          {tabAllowed && tab === "studio" && (
            <Studio
              orbit={panel(firstFlowOrAssistant)}
              assistants={assistants}
              flows={flows}
              showAssistants={perms.can("assistants")}
              showFlows={perms.can("flows")}
              providers={providers}
              loaded={providersLoaded}
              onOpen={openApp}
              onAdded={(app) =>
                app.kind === "assistant"
                  ? setAssistants((l) => [app.value, ...l.filter((x) => x.id !== app.value.id)])
                  : setFlows((l) => [app.value, ...l.filter((x) => x.id !== app.value.id)])
              }
              onChanged={refreshApps}
              onGoProviders={() => navigate(integrationsPath(orbit.id, "providers"))}
              onProvidersChanged={loadProviders}
            />
          )}
          {tabAllowed && tab === "snippets" && <SnippetsPage orbit={panel("flows")} />}
          {tabAllowed && tab === "text-generators" && <Redirect to={orbitPath(orbit.id, "studio")} />}
          {tabAllowed && tab === "agents" && <AgentsPage orbit={panel("assistants")} accountId={account.id} providers={providers} />}
          {tabAllowed && tab === "knowledge" && (
            <Libraries orbit={panel("libraries")} libraries={libraries} providers={providers} onOpen={(id) => navigate(orbitPath(orbit.id, "knowledge", id))} onChanged={loadLibraries} />
          )}
          {tabAllowed && tab === "integrations" && <Integrations orbitId={orbit.id} sections={integrationSections} active={route?.item} />}
          {tabAllowed && tab === "marketplace" && <Marketplace orbit={panel(firstFlowOrAssistant)} onOpenApp={(_kind, id) => openApp(id)} />}
        </main>
      )}
      {settingsTab !== null && (
        <SettingsDialog
          orbit={orbit}
          account={account}
          perms={perms}
          tab={settingsTab}
          members={members}
          invites={invites}
          assistants={assistants}
          flows={flows}
          libraries={libraries}
          onMembersChanged={loadMembers}
          onRenamed={onRoleChanged}
          onLeft={onLeft}
        />
      )}
    </Shell>
  );
}

function PageTitle({ value }: { value: string }) {
  useTitle(value);
  return null;
}

/** Moves to `to` once rendered: a list address that has no page of its own. */
function Redirect({ to }: { to: string }) {
  useEffect(() => navigate(to, { replace: true }), [to]);
  return null;
}
