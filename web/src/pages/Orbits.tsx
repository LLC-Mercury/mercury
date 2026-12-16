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
import { Assistants } from "./Assistants";
import { Connectors } from "./Connectors";
import { Flows } from "./Flows";
import { Libraries } from "./Libraries";
import { LibraryPage } from "./LibraryPage";
import { Providers } from "./Providers";
import { Spend } from "./Spend";
import { Audit } from "./Audit";
import { PlanTab } from "../billing/PlanTab";
import { useBillingText } from "../billing/strings";
import { useAuditText } from "./auditStrings";
import { Members } from "./Members";
import { OrbitSettings } from "./OrbitSettings";
import { useAccountText } from "./accountStrings";
import { useOrbitPermissions, type OrbitPermissions } from "./permissions";
import { Notifications } from "./Notifications";
import { Shell, type NavGroup, type ShellUser } from "../shell/Shell";
import { CreateOrbit, OrbitSwitcher } from "../shell/OrbitSwitcher";
import { useShellText } from "../shell/shellStrings";
import type { IconName } from "../shell/icons";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { Droplet } from "../components/Droplet";
import { ImportBlueprint } from "../launch/ImportBlueprint";
import { useLaunchText } from "../launch/strings";
import { TemplatesEntry } from "../templates/TemplatesEntry";
import { TemplateGallery } from "../templates/Templates";
import { navigate, orbitPath, useRoute, useTitle, type OrbitRoute, type Tab } from "../router";
import { NotFound } from "../router/NotFound";

// The flow editor and its canvas library load only when a flow is opened.
const FlowEditor = lazy(() => import("../flow/FlowEditor"));
const Insights = lazy(() => import("../launch/Insights").then((x) => ({ default: x.Insights })));

// Providers per orbit, kept from the last load so an item page opens without waiting for them.
const providersSeen = new Map<string, Provider[]>();

export function Orbits({ account, shell, notice }: { account: Account; shell: ShellUser; notice?: ReactNode }) {
  const { t } = useI18n();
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
    <Shell user={shell} groups={[]} switcher={(rail) => <OrbitSwitcher orbits={orbits} current={null} rail={rail} onCreated={created} />}>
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

/** A flow, an assistant or a library opened on a page of its own. */
function ItemPage({ orbit, perms, route }: { orbit: Orbit; perms: OrbitPermissions; route: OrbitRoute }) {
  const tab = route.tab as "assistants" | "flows" | "libraries";
  const item = route.item!;
  const [providers, setProviders] = useState<Provider[] | null>(() => providersSeen.get(orbit.id) ?? null);
  useEffect(() => {
    api
      .providers(orbit.id)
      .then((p) => (providersSeen.set(orbit.id, p), setProviders(p)))
      .catch(() => setProviders((p) => p ?? []));
  }, [orbit.id]);
  const back = orbitPath(orbit.id, tab);
  const close = () => navigate(back);
  // Logs and metrics of an app follow the same area as the orbit's Insights page.
  const insights = perms.can("launch") ? perms.orbitFor(orbit, "launch") : undefined;

  if (!perms.can(tab)) {
    return (
      <main className="shell-page">
        <NotFound what="tab" back={orbitPath(orbit.id)} />
      </main>
    );
  }
  const splash = (
    <div className="splash" aria-busy="true">
      <Droplet size={72} />
    </div>
  );
  if (!providers) return splash;
  const o = perms.orbitFor(orbit, tab);
  if (tab === "libraries") return <LibraryPage orbit={o} libraryId={item} providers={providers} view={route.view} onClose={close} />;
  if (tab === "flows") {
    return (
      <Suspense fallback={splash}>
        <FlowEditor orbit={o} flowId={item} providers={providers} view={route.view} insights={insights} onClose={close} />
      </Suspense>
    );
  }
  return (
    <AssistantStudio
      orbit={o}
      assistantId={item}
      providers={providers}
      view={route.view}
      insights={insights}
      onClose={close}
    />
  );
}

/** Data for one orbit, loaded once and shared by the sidebar (counts) and the open page. */
function OrbitWorkspace(props: {
  orbit: Orbit;
  orbits: Orbit[] | null;
  account: Account;
  shell: ShellUser;
  notice?: ReactNode;
  onCreated: (o: Orbit) => void;
  onLeft: () => void;
  onRoleChanged: () => void;
  /** Absent on "/", where the first orbit is shown on its first section. */
  route?: OrbitRoute;
}) {
  const { orbit, orbits, account, shell, notice, onCreated, onLeft, onRoleChanged, route } = props;
  const perms = useOrbitPermissions(orbit.id);
  const openItem = (tab: Tab, id: string) => navigate(orbitPath(orbit.id, tab, id));
  const { t } = useI18n();
  const lt = useLaunchText();
  const st = useShellText();
  const [members, setMembers] = useState<Member[]>([]);
  const [invites, setInvites] = useState<Invite[]>([]);
  const [providers, setProviders] = useState<Provider[]>([]);
  const [providersLoaded, setProvidersLoaded] = useState(false);
  const [assistants, setAssistants] = useState<Assistant[]>([]);
  const [libraries, setLibraries] = useState<Library[]>([]);
  const [connectors, setConnectors] = useState<Connector[]>([]);
  const [flows, setFlows] = useState<Flow[]>([]);
  const [live, setLive] = useState(false);
  const canSeeInvites = orbit.role === "owner" || orbit.role === "admin";
  const auditText = useAuditText();
  const bt = useBillingText();
  const at = useAccountText();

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
      .catch(() => setAssistants([]));

  const loadLibraries = () =>
    api
      .libraries(orbit.id)
      .then(setLibraries)
      .catch(() => setLibraries([]));

  const loadFlows = () =>
    api
      .flows(orbit.id)
      .then(setFlows)
      .catch(() => setFlows([]));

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

  // Sections, in sidebar order. A custom role may take whole areas away (`area`);
  // the server refuses them too, this only decides what is shown.
  type Section = { id: Tab; label: string; icon: IconName; count: number; area: Area; group: "workshop" | "observe" | "orbit"; adminOnly?: boolean; areas?: Area[] };
  const sections: Section[] = [
    // Templates create assistants and flows, so either area opens them.
    { id: "templates", label: st.templates, icon: "templates", count: 0, area: "assistants", areas: ["assistants", "flows"], group: "workshop" },
    { id: "assistants", label: t.tabAssistants, icon: "assistants", count: assistants.length, area: "assistants", group: "workshop" },
    { id: "flows", label: t.tabFlows, icon: "flows", count: flows.length, area: "flows", group: "workshop" },
    { id: "libraries", label: t.tabLibraries, icon: "libraries", count: libraries.length, area: "libraries", group: "workshop" },
    { id: "tools", label: t.tabTools, icon: "tools", count: connectors.filter((c) => c.kind !== "builtin").length, area: "tools", group: "workshop" },
    { id: "insights", label: lt.tab, icon: "insights", count: 0, area: "launch", group: "observe" },
    { id: "spend", label: t.tabSpend, icon: "spend", count: 0, area: "spend", group: "observe" },
    { id: "audit", label: auditText.tab, icon: "audit", count: 0, area: "settings", group: "observe", adminOnly: true },
    // Only the visible label is new; the tab id and its URL stay "providers".
    { id: "providers", label: st.providers, icon: "providers", count: providers.length, area: "settings", group: "orbit" },
    { id: "members", label: t.tabMembers, icon: "members", count: members.length, area: "members", group: "orbit" },
    { id: "notify", label: t.tabNotify, icon: "notify", count: 0, area: "settings", group: "orbit", adminOnly: true },
    { id: "plan", label: bt.tab, icon: "plan", count: 0, area: "settings", group: "orbit" },
    { id: "settings", label: at.settingsTab, icon: "settings", count: 0, area: "settings", group: "orbit", adminOnly: true },
  ];
  const visible = sections.filter((s) => (!s.adminOnly || canSeeInvites) && (s.areas ?? [s.area]).some((a) => perms.can(a)));
  const groupName = { workshop: st.groupWorkshop, observe: st.groupObserve, orbit: st.groupOrbit };
  // A group with nothing the person may open is not shown.
  const groups: NavGroup[] = (["workshop", "observe", "orbit"] as const)
    .map((g) => ({
      id: g,
      label: groupName[g],
      items: visible.filter((s) => s.group === g).map((s) => ({ id: s.id, to: orbitPath(orbit.id, s.id), label: s.label, icon: s.icon, count: s.count })),
    }))
    .filter((g) => g.items.length > 0);

  // /o/{orbit} opens the first section the person may see; one they may not see says so.
  // Templates are a helper, not the home of an orbit: the default is the first of the others.
  const home = visible.find((s) => s.id !== "templates") ?? visible[0];
  const tab: Tab = route?.tab ?? home?.id ?? "assistants";
  const tabAllowed = visible.some((s) => s.id === tab);
  const tabLabel = sections.find((s) => s.id === tab)?.label;
  const isItem = !!route?.item;
  const panel = (area: Area): Orbit => perms.orbitFor(orbit, area);

  return (
    <Shell
      user={shell}
      groups={groups}
      activeId={tabAllowed ? tab : undefined}
      switcher={(rail) => <OrbitSwitcher orbits={orbits} current={orbit} rail={rail} onCreated={onCreated} />}
      title={tabAllowed ? tabLabel : undefined}
      crumb={orbit.name}
      live={live}
      itemMode={isItem}
    >
      {notice}
      {/* Editors set their own page titles; the sections set theirs here. */}
      {!isItem && <PageTitle value={tabAllowed && tabLabel ? `${tabLabel} - ${orbit.name}` : orbit.name} />}
      {isItem ? (
        <ItemPage orbit={orbit} perms={perms} route={route!} />
      ) : (
        <main className={tab === "templates" ? "shell-page is-wide" : "shell-page"} aria-live="polite">
        {!tabAllowed && <NotFound what="tab" back={home ? orbitPath(orbit.id, home.id) : undefined} />}
        {tabAllowed && (
          <>
        {tab === "templates" && (
          <TemplateGallery
            inline
            orbit={panel(perms.can("assistants") ? "assistants" : "flows")}
            providers={providers}
            onClose={() => undefined}
            onOpen={(kind, id) => openItem(kind === "assistant" ? "assistants" : "flows", id)}
            onCreated={() => (loadAssistants(), loadFlows(), loadLibraries())}
          />
        )}
        {(tab === "assistants" || tab === "flows") && (
        <TemplatesEntry
          orbit={panel("assistants")}
          providers={providers}
          onOpenAssistant={(id) => openItem("assistants", id)}
          onOpenFlow={(id) => openItem("flows", id)}
          onCreated={() => (loadAssistants(), loadFlows(), loadLibraries())}
        />
      )}
      {tab === "assistants" && (
        <Assistants
          orbit={panel("assistants")}
          assistants={assistants}
          providers={providers}
          loaded={providersLoaded}
          onOpen={(id) => openItem("assistants", id)}
          onGoProviders={() => navigate(orbitPath(orbit.id, "providers"))}
          onProvidersChanged={loadProviders}
        />
      )}
      {tab === "flows" && (
        <Flows orbit={panel("flows")} flows={flows} onOpen={(id) => openItem("flows", id)} />
      )}
      {tab === "libraries" && (
        <Libraries
          orbit={panel("libraries")}
          libraries={libraries}
          providers={providers}
          onOpen={(id) => openItem("libraries", id)}
          onChanged={loadLibraries}
        />
      )}
      {tab === "tools" && (
        <Connectors orbit={panel("tools")} connectors={connectors} onChanged={loadConnectors} />
      )}
      {tab === "notify" && canSeeInvites && <Notifications orbit={panel("settings")} />}
      {tab === "providers" && (
        <Providers
          orbit={panel("settings")}
          providers={providers}
          onChanged={loadProviders}
        />
      )}
      {tab === "spend" && <Spend orbit={panel("spend")} />}
      {tab === "insights" && (
        <Suspense fallback={null}>
          <Insights
            orbit={panel("launch")}
            apps={[
              ...assistants.map((a) => ({ id: a.id, name: a.name, kind: "assistant" as const })),
              ...flows.map((f) => ({ id: f.id, name: f.name, kind: f.kind === "chat" ? ("chat_flow" as const) : ("flow" as const) })),
            ]}
          />
        </Suspense>
      )}
      {(tab === "assistants" || tab === "flows") && panel(tab).role !== "viewer" && (
        <ImportBlueprint orbitId={orbit.id} onDone={() => (loadAssistants(), loadFlows())} />
      )}
      {tab === "audit" && canSeeInvites && <Audit orbit={panel("settings")} />}
      {tab === "plan" && <PlanTab orbit={panel("settings")} />}
      {tab === "settings" && canSeeInvites && <OrbitSettings orbit={panel("settings")} onRenamed={onRoleChanged} onDeleted={onLeft} />}
      {tab === "members" && (
        <Members
          orbit={panel("members")}
          account={account}
          members={members}
          invites={invites}
          items={{ assistants, flows, libraries }}
          canEditRoles={panel("members").role === "owner" || panel("members").role === "admin"}
          onChanged={loadMembers}
          onLeft={onLeft}
        />
      )}
          </>
        )}
        </main>
      )}
    </Shell>
  );
}

function PageTitle({ value }: { value: string }) {
  useTitle(value);
  return null;
}
