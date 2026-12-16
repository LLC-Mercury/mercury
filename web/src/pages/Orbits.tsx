import { AnimatePresence, m } from "motion/react";
import { lazy, Suspense, useEffect, useRef, useState, type FormEvent } from "react";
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
import { OrbitGlyph } from "../components/OrbitGlyph";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { Droplet } from "../components/Droplet";
import { ImportBlueprint } from "../launch/ImportBlueprint";
import { useLaunchText } from "../launch/strings";
import { TemplatesEntry } from "../templates/TemplatesEntry";
import { Link, navigate, orbitPath, useRoute, useTitle, type OrbitRoute, type Tab } from "../router";
import { NotFound } from "../router/NotFound";

// The flow editor and its canvas library load only when a flow is opened.
const FlowEditor = lazy(() => import("../flow/FlowEditor"));
const Insights = lazy(() => import("../launch/Insights").then((x) => ({ default: x.Insights })));

// Providers per orbit, kept from the last load so an item page opens without waiting for them.
const providersSeen = new Map<string, Provider[]>();

export function Orbits({ account }: { account: Account }) {
  const { t, lang } = useI18n();
  const at = useAccountText();
  const route = useRoute();
  const [orbits, setOrbits] = useState<Orbit[] | null>(null);
  const [creating, setCreating] = useState(false);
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
  const perms = useOrbitPermissions(current?.id);
  const dateFmt = new Intl.DateTimeFormat(lang, {
    day: "numeric",
    month: "long",
    year: "numeric",
  });
  useTitle(t.orbits);

  if (route.kind === "orbit" && route.item && current) {
    return <ItemPage orbit={current} perms={perms} route={route} />;
  }

  return (
    <main className="orbits">
      <section className="orbits-list" aria-labelledby="orbits-title">
        <h1 id="orbits-title">{t.orbits}</h1>
        <p className="lead">{t.orbitsLead}</p>
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}

        {orbits?.length === 0 && <p className="muted">{at.noOrbits}</p>}
        <ul className="orbit-rows">
          <AnimatePresence initial={false}>
            {orbits?.map((o) => (
              <m.li
                key={o.id}
                layout
                initial={{ opacity: 0, height: 0 }}
                animate={{ opacity: 1, height: "auto" }}
                transition={{ duration: 0.25, ease: [0.2, 0.7, 0.2, 1] }}
              >
                <Link
                  className="orbit-row"
                  to={orbitPath(o.id)}
                  aria-current={o.id === wanted ? "true" : undefined}
                >
                  <OrbitGlyph id={o.id} />
                  <span className="orbit-row-name">{o.name}</span>
                  <span className="orbit-row-role">{t.role[o.role]}</span>
                </Link>
              </m.li>
            ))}
          </AnimatePresence>
        </ul>

        {creating ? (
          <CreateOrbit
            onCancel={() => setCreating(false)}
            onCreated={(o) => {
              setOrbits((list) => [...(list ?? []), o]);
              navigate(orbitPath(o.id));
              setCreating(false);
            }}
          />
        ) : (
          <button className="btn btn-quiet" onClick={() => setCreating(true)}>
            {t.newOrbit}
          </button>
        )}
      </section>

      <section className="orbit-detail" aria-live="polite">
        {missingOrbit && <NotFound what="orbit" />}
        <AnimatePresence mode="wait">
          {current && (
            <m.div
              key={current.id}
              initial={{ opacity: 0, x: 12 }}
              animate={{ opacity: 1, x: 0 }}
              exit={{ opacity: 0, x: -12 }}
              transition={{ duration: 0.2 }}
            >
              <OrbitDetail
                orbit={current}
                account={account}
                perms={perms}
                created={dateFmt.format(new Date(current.created_at))}
                onLeft={() => {
                  navigate("/", { replace: true });
                  reload();
                }}
                onRoleChanged={reload}
                route={route.kind === "orbit" ? route : undefined}
              />
            </m.div>
          )}
        </AnimatePresence>
      </section>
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

  if (!perms.can(tab)) {
    return (
      <main className="orbits">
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
  if (tab === "libraries") return <LibraryPage orbit={o} libraryId={item} providers={providers} onClose={close} />;
  if (tab === "flows") {
    return (
      <Suspense fallback={splash}>
        <FlowEditor orbit={o} flowId={item} providers={providers} onClose={close} />
      </Suspense>
    );
  }
  return (
    <AssistantStudio
      orbit={o}
      assistantId={item}
      providers={providers}
      pane={route.view === "access" || route.view === "site" ? route.view : "setup"}
      onPane={(p) => navigate(orbitPath(orbit.id, "assistants", item) + (p === "setup" ? "" : `/${p}`))}
      onClose={close}
    />
  );
}

function CreateOrbit({
  onCreated,
  onCancel,
}: {
  onCreated: (o: Orbit) => void;
  onCancel: () => void;
}) {
  const { t } = useI18n();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => input.current?.focus(), []);

  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      onCreated(
        await api.createOrbit(
          String(new FormData(e.currentTarget).get("name") ?? ""),
        ),
      );
    } catch (err) {
      setError(errorText(t, err));
      setBusy(false);
    }
  }

  return (
    <m.form
      className="create-orbit"
      onSubmit={submit}
      initial={{ opacity: 0, y: -4 }}
      animate={{ opacity: 1, y: 0 }}
    >
      <label className="field" htmlFor="orbit-name">
        <span className="field-label">{t.orbitName}</span>
        <input
          id="orbit-name"
          name="name"
          ref={input}
          maxLength={100}
          required
        />
      </label>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <div className="row-actions">
        <button className="btn btn-primary" type="submit" disabled={busy}>
          {t.create}
        </button>
        <button className="btn btn-quiet" type="button" onClick={onCancel}>
          {t.cancel}
        </button>
      </div>
    </m.form>
  );
}

function OrbitDetail(props: {
  orbit: Orbit;
  account: Account;
  perms: OrbitPermissions;
  created: string;
  onLeft: () => void;
  onRoleChanged: () => void;
  /** Absent on "/", where the first orbit is shown on its first tab. */
  route?: OrbitRoute;
}) {
  const {
    orbit,
    account,
    perms,
    created,
    onLeft,
    onRoleChanged,
    route,
  } = props;
  const openItem = (tab: Tab, id: string) => navigate(orbitPath(orbit.id, tab, id));
  const { t } = useI18n();
  const lt = useLaunchText();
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

  const allTabs: [Tab, string, number][] = [
    ["assistants", t.tabAssistants, assistants.length],
    ["flows", t.tabFlows, flows.length],
    ["libraries", t.tabLibraries, libraries.length],
    ["tools", t.tabTools, connectors.filter((c) => c.kind !== "builtin").length],
    ...(canSeeInvites ? [["notify", t.tabNotify, 0] as [Tab, string, number]] : []),
    ["providers", t.tabProviders, providers.length],
    ["spend", t.tabSpend, 0],
    ["insights", lt.tab, 0],
    ["members", t.tabMembers, members.length],
    ["plan", bt.tab, 0],
    ...(canSeeInvites ? [["audit", auditText.tab, 0] as [Tab, string, number]] : []),
    ...(canSeeInvites ? [["settings", at.settingsTab, 0] as [Tab, string, number]] : []),
  ];

  // A custom role may take whole areas away; the server refuses them too.
  const tabArea: Record<Tab, Area> = {
    assistants: "assistants",
    flows: "flows",
    libraries: "libraries",
    tools: "tools",
    notify: "settings",
    providers: "settings",
    spend: "spend",
    insights: "launch",
    members: "members",
    audit: "settings",
    plan: "settings",
    settings: "settings",
  };
  const tabs = allTabs.filter(([id]) => perms.can(tabArea[id]));
  // /o/{orbit} opens the first tab the person may see; a tab they may not see says so.
  const tab: Tab = route?.tab ?? tabs[0]?.[0] ?? "assistants";
  const tabAllowed = tabs.some(([id]) => id === tab);
  const tabLabel = allTabs.find(([id]) => id === tab)?.[1];
  useTitle(tabAllowed && tabLabel ? `${tabLabel} - ${orbit.name}` : orbit.name);
  const panel = (area: Area): Orbit => perms.orbitFor(orbit, area);

  // The strip scrolls sideways when there are many tabs: keep the active one in view.
  useEffect(() => {
    const el = document.getElementById(`tab-${tab}`);
    if (!el || typeof el.scrollIntoView !== "function") return;
    const calm = window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;
    el.scrollIntoView({ block: "nearest", inline: "nearest", behavior: calm ? "auto" : "smooth" });
  }, [tab, tabs.length]);

  return (
    <>
      <div className="detail-head">
        <OrbitGlyph id={orbit.id} size={64} />
        <div>
          <h2>{orbit.name}</h2>
          <p className="muted">
            {t.created} {created}, {t.role[orbit.role].toLowerCase()}
            {perms.perms?.custom_role ? `, ${perms.perms.custom_role.name}` : ""}
          </p>
        </div>
        <span
          className={`live ${live ? "is-live" : ""}`}
          title={live ? t.live : t.offline}
        >
          <span className="live-dot" aria-hidden="true" />
          <span className="sr-only">{live ? t.live : t.offline}</span>
        </span>
      </div>

      <div className="tabs" role="tablist">
        {tabs.map(([id, label, n]) => (
          <Link
            key={id}
            role="tab"
            id={`tab-${id}`}
            to={orbitPath(orbit.id, id)}
            aria-selected={tab === id}
            aria-controls={`panel-${id}`}
          >
            {label}
            {n > 0 && <span className="tab-count">{n}</span>}
            {tab === id && (
              <m.span
                className="tab-rule"
                layoutId="tab-rule"
                transition={{ type: "spring", stiffness: 500, damping: 40 }}
              />
            )}
          </Link>
        ))}
      </div>

      {!tabAllowed && <NotFound what="tab" back={tabs[0] ? orbitPath(orbit.id, tabs[0][0]) : undefined} />}
      {tabAllowed && (
      <div
        role="tabpanel"
        id={`panel-${tab}`}
        aria-labelledby={`tab-${tab}`}
        className="tab-panel"
      >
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
      </div>
      )}
    </>
  );
}
