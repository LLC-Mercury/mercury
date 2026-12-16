// The console's URL scheme as plain data: no React, no browser globals, so it
// can be tested on its own. router/index.tsx wires it to the History API.
//
//   /                                  the orbit list
//   /o/{orbit}                         an orbit, on its first tab
//   /o/{orbit}/{tab}                   a tab: assistants, flows, libraries, ...
//   /o/{orbit}/assistants/{id}         an assistant's studio (setup pane)
//   /o/{orbit}/assistants/{id}/access  ... its access or site pane
//   /o/{orbit}/flows/{id}              a flow in the editor
//   /o/{orbit}/flows/{id}/runs         ... with the run history open
//   /o/{orbit}/flows/{id}/runs/{run}   ... and one run opened
//   /o/{orbit}/libraries/{id}          a knowledge library
//   /account, /operator                the person's own page, the operator's page

export const TABS = [
  "assistants",
  "flows",
  "libraries",
  "tools",
  "notify",
  "providers",
  "spend",
  "insights",
  "members",
  "plan",
  "audit",
  "settings",
] as const;
export type Tab = (typeof TABS)[number];

/** Tabs whose rows open a page of their own. */
export type ItemTab = "assistants" | "flows" | "libraries";
const itemTabs: readonly string[] = ["assistants", "flows", "libraries"];
const assistantViews: readonly string[] = ["access", "site"];

export type OrbitRoute = {
  kind: "orbit";
  orbit: string;
  /** Absent for /o/{orbit}: the first tab the person may see. */
  tab?: Tab;
  item?: string;
  /** assistants: "access" | "site"; flows: "runs". */
  view?: string;
  /** A flow run, with view "runs". */
  run?: string;
};

export type Route =
  | { kind: "home" }
  | { kind: "account" }
  | { kind: "operator" }
  | OrbitRoute
  /** A path that is not a console page. */
  | { kind: "missing"; path: string };

const id = /^[A-Za-z0-9_-]{1,200}$/;

export function parseRoute(pathname: string): Route {
  const missing: Route = { kind: "missing", path: pathname };
  let parts: string[];
  try {
    parts = pathname.split("/").filter((_, i, a) => !(i === a.length - 1 && a[i] === "") || a.length === 1);
    parts = parts.slice(1).map(decodeURIComponent);
  } catch {
    return missing;
  }
  if (parts.length === 0) return { kind: "home" };
  if (parts.some((p) => p === "")) return missing;
  const [head, ...rest] = parts;
  if (head === "account" && rest.length === 0) return { kind: "account" };
  if (head === "operator" && rest.length === 0) return { kind: "operator" };
  if (head !== "o" || rest.length === 0 || rest.length > 5) return missing;

  const [orbit, tab, item, view, run] = rest;
  if (!id.test(orbit)) return missing;
  if (tab === undefined) return { kind: "orbit", orbit };
  if (!(TABS as readonly string[]).includes(tab)) return missing;
  const r: OrbitRoute = { kind: "orbit", orbit, tab: tab as Tab };
  if (item === undefined) return r;
  if (!itemTabs.includes(tab) || !id.test(item)) return missing;
  r.item = item;
  if (view === undefined) return r;
  if (tab === "assistants" && assistantViews.includes(view) && run === undefined) return { ...r, view };
  if (tab === "flows" && view === "runs") {
    if (run === undefined) return { ...r, view };
    if (id.test(run)) return { ...r, view, run };
  }
  return missing;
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
      const seg = [route.orbit, route.tab, route.item, route.view, route.run];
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

/**
 * A console path that is safe to send someone to after sign-in: same-origin
 * (a single leading slash, no scheme, no backslash) and a real console page.
 * The query and fragment are dropped. Anything else gives null.
 */
export function safeNext(next: string | null | undefined): string | null {
  if (!next || next[0] !== "/" || next[1] === "/" || next[1] === "\\" || /[\\\u0000-\u001f]/.test(next)) return null;
  const path = next.split(/[?#]/)[0];
  const r = parseRoute(path);
  if (r.kind === "missing" || r.kind === "home") return null;
  return toPath(r);
}
