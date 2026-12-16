// The console's URL scheme as plain data: no React, no browser globals, so it
// can be tested on its own. router/index.tsx wires it to the History API.
//
//   /                                  the orbit list
//   /o/{orbit}                         an orbit, on its home page
//   /o/{orbit}/home                    greeting, templates, recent apps
//   /o/{orbit}/studio                  every app (assistants and flows) in one list
//   /o/{orbit}/agents                  assistants that use tools
//   /o/{orbit}/knowledge               the knowledge bases
//   /o/{orbit}/knowledge/{id}          a knowledge base (its documents)
//   /o/{orbit}/knowledge/{id}/{view}   ... or its search test or settings
//   /o/{orbit}/integrations            models (the first section)
//   /o/{orbit}/integrations/{sub}      providers, tools, triggers, ...
//   /o/{orbit}/marketplace             templates and shared apps
//   /o/{orbit}/apps/{id}               an app, on its first section (orchestration)
//   /o/{orbit}/apps/{id}/{view}        ... or one of its other sections (access, logs, annotations, monitoring)
//   /account, /operator                the person's own page, the operator's page
//
// Query parameters (not part of a Route, read with useSearch()):
//   ?settings={tab}                    the workspace settings dialog, on one of SETTINGS_TABS
//   ?panel=history|vars&run={id}       the flow editor's side panel (run history, variables)
//
// Every URL of the earlier console (/o/x/assistants/a1/site, /o/x/flows/f1/runs/r1,
// /o/x/libraries/l1, /o/x/members ...) still works: legacyRedirect gives its new place.

export const TABS = ["home", "studio", "snippets", "text-generators", "agents", "knowledge", "integrations", "marketplace", "apps"] as const;
export type Tab = (typeof TABS)[number];

/**
 * The sections of Integrations. Adding one here (and a section in pages/Integrations.tsx)
 * is all a new section needs for its URL.
 */
export const INTEGRATION_SUBS = ["providers", "tools", "triggers", "sources", "skills", "strategies", "plugin-permissions", "plugin-debug", "plugin-endpoints", "filescan"] as const;

/** The sections of an app after its id; the first section (orchestration) has no segment. */
export const APP_VIEWS = ["access", "logs", "annotations", "monitoring"] as const;
/** The sections of a knowledge base after its id; the documents have no segment. */
export const LIBRARY_VIEWS = ["pipeline", "search", "settings"] as const;
/** The sections of an agent after its id; configuration has no segment. */
export const AGENT_VIEWS = ["access", "logs", "monitoring"] as const;

/** The tabs of the workspace settings dialog. */
export const SETTINGS_TABS = ["members", "plan", "spend", "analytics", "notify", "ip", "branding", "archive", "audit", "general"] as const;
export type SettingsTab = (typeof SETTINGS_TABS)[number];

export type OrbitRoute = {
  kind: "orbit";
  orbit: string;
  /** Absent for /o/{orbit}: the home page. */
  tab?: Tab;
  /** An app or knowledge base id; for "integrations" the section. */
  item?: string;
  /** A section of the app or knowledge base. Absent for its first section. */
  view?: string;
};

export type Route =
  | { kind: "home" }
  | { kind: "account" }
  | { kind: "operator" }
  | OrbitRoute
  /** A path that is not a console page. */
  | { kind: "missing"; path: string };

const id = /^[A-Za-z0-9_-]{1,200}$/;
const has = (o: object, k: string) => Object.prototype.hasOwnProperty.call(o, k);

function split(pathname: string): string[] | null {
  try {
    const parts = pathname.split("/").filter((_, i, a) => !(i === a.length - 1 && a[i] === "") || a.length === 1);
    return parts.slice(1).map(decodeURIComponent);
  } catch {
    return null;
  }
}

export function parseRoute(pathname: string): Route {
  const missing: Route = { kind: "missing", path: pathname };
  const parts = split(pathname);
  if (!parts) return missing;
  if (parts.length === 0) return { kind: "home" };
  if (parts.some((p) => p === "")) return missing;
  const [head, ...rest] = parts;
  if (head === "account" && rest.length === 0) return { kind: "account" };
  if (head === "operator" && rest.length === 0) return { kind: "operator" };
  if (head !== "o" || rest.length === 0 || rest.length > 4) return missing;

  const [orbit, tab, item, view] = rest;
  if (!id.test(orbit)) return missing;
  if (tab === undefined) return { kind: "orbit", orbit };
  if (!(TABS as readonly string[]).includes(tab)) return missing;
  const r: OrbitRoute = { kind: "orbit", orbit, tab: tab as Tab };
  if (item === undefined) return tab === "apps" ? missing : r;
  if (view !== undefined && tab !== "apps" && tab !== "knowledge" && tab !== "agents" && tab !== "text-generators") return missing;
  switch (tab) {
    case "integrations":
      if (!(INTEGRATION_SUBS as readonly string[]).includes(item)) return missing;
      return { ...r, item };
    case "apps":
    case "agents":
    case "text-generators":
    case "knowledge": {
      if (!id.test(item)) return missing;
      r.item = item;
      if (view === undefined) return r;
      const views: readonly string[] = tab === "apps" ? APP_VIEWS : tab === "agents" || tab === "text-generators" ? AGENT_VIEWS : LIBRARY_VIEWS;
      return views.includes(view) ? { ...r, view } : missing;
    }
    default:
      return missing;
  }
}

export function toPath(route: Route): string {
  switch (route.kind) {
    case "home":
      return "/";
    case "account":
      return "/account";
    case "operator":
      return "/operator";
    case "missing":
      return route.path;
    case "orbit": {
      const seg = [route.orbit, route.tab, route.item, route.view];
      const used: string[] = [];
      for (const s of seg) {
        if (s === undefined) break;
        used.push(encodeURIComponent(s));
      }
      return "/o/" + used.join("/");
    }
  }
}

/** The path of a tab, or of one of its items. */
export const orbitPath = (orbit: string, tab?: Tab, item?: string) => toPath({ kind: "orbit", orbit, tab, item });

/** The path of an app (assistant or flow), on one of its sections; without one, orchestration. */
export const appPath = (orbit: string, appId: string, view?: string) => toPath({ kind: "orbit", orbit, tab: "apps", item: appId, view });

/** The path of a knowledge base, on one of its sections. */
export const knowledgePath = (orbit: string, libraryId?: string, view?: string) =>
  toPath({ kind: "orbit", orbit, tab: "knowledge", item: libraryId, view });

/** The path of one section of Integrations. */
export const integrationsPath = (orbit: string, sub?: string) => toPath({ kind: "orbit", orbit, tab: "integrations", item: sub });

/** A page of an orbit with the settings dialog open on a tab. */
export const settingsPath = (orbit: string, tab: SettingsTab) => `${orbitPath(orbit, "home")}?settings=${tab}`;

// ---- the earlier URL scheme ----

// The old tabs that became tabs of the settings dialog.
const settingsOf: Record<string, SettingsTab> = {
  members: "members",
  plan: "plan",
  spend: "spend",
  insights: "analytics",
  notify: "notify",
  audit: "audit",
  settings: "general",
};

// The old section of an assistant or a flow, and where it went.
const appViewOf: Record<string, string | undefined> = {
  access: "access",
  site: "access",
  triggers: "access",
  api: "access",
  share: "access",
  logs: "logs",
  monitoring: "monitoring",
};

/**
 * Where an address of the earlier console lives now, or null when it is not one
 * (a current address and a nonsense one both give null). The answer may carry a
 * query: the settings dialog, the editor's run history.
 */
export function legacyRedirect(pathname: string): string | null {
  const parts = split(pathname);
  if (!parts || parts.some((p) => p === "") || parts[0] !== "o" || parts.length < 3 || parts.length > 6) return null;
  const [, orbit, tab, item, view, run] = parts;
  if (!id.test(orbit)) return null;
  const enc = encodeURIComponent;
  const o = enc(orbit);
  const named = (to: string) => `/o/${o}/${to}`;

  if (has(settingsOf, tab)) return item === undefined ? `${named("home")}?settings=${settingsOf[tab]}` : null;
  switch (tab) {
    case "templates":
      return item === undefined ? named("home") : null;
    case "providers":
    case "tools":
      return item === undefined ? named(`integrations/${tab}`) : null;
    case "libraries": {
      if (item === undefined) return named("knowledge");
      if (!id.test(item) || run !== undefined) return null;
      if (view === undefined) return named(`knowledge/${enc(item)}`);
      return (LIBRARY_VIEWS as readonly string[]).includes(view) ? named(`knowledge/${enc(item)}/${view}`) : null;
    }
    case "assistants":
    case "flows": {
      if (item === undefined) return named("studio");
      if (!id.test(item) || (run !== undefined && !(tab === "flows" && view === "runs"))) return null;
      const app = `apps/${enc(item)}`;
      if (view === undefined) return named(app);
      if (view === "runs" || view === "versions") {
        if (tab !== "flows") return null;
        if (view === "versions" && run !== undefined) return null;
        if (run !== undefined && !id.test(run)) return null;
        const q = view === "versions" ? "?panel=versions" : `?panel=history${run !== undefined ? `&run=${enc(run)}` : ""}`;
        return named(app) + q;
      }
      // What each kind of app had: an assistant access, site, logs, monitoring; a flow also
      // triggers, api and share (the section "runs" and "versions" are handled above).
      const had = tab === "assistants" ? ["access", "site", "logs", "monitoring"] : ["triggers", "api", "share", "logs", "monitoring"];
      const to = had.includes(view) && has(appViewOf, view) ? appViewOf[view] : undefined;
      if (!to) return null;
      return named(`${app}/${to}`);
    }
  }
  return null;
}

/**
 * A console path that is safe to send someone to after sign-in: same-origin
 * (a single leading slash, no scheme, no backslash) and a real console page.
 * The fragment is dropped; the query is kept only where the console itself
 * asked for it (an old address that now lives in a dialog or a panel). Anything
 * else gives null.
 */
export function safeNext(next: string | null | undefined): string | null {
  if (!next || next[0] !== "/" || next[1] === "/" || next[1] === "\\" || /[\\\u0000-\u001f]/.test(next)) return null;
  const path = next.split(/[?#]/)[0];
  const moved = legacyRedirect(path);
  const r = parseRoute(moved ? moved.split("?")[0] : path);
  if (r.kind === "missing" || r.kind === "home") return null;
  return moved ?? toPath(r);
}
