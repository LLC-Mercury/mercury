import { useEffect, useMemo, useSyncExternalStore, type AnchorHTMLAttributes, type MouseEvent } from "react";
import { parseRoute, toPath, type Route } from "./routes";

export * from "./routes";

// A tiny History API router: the path is the single source of truth, pages read
// it with useRoute() and change it with navigate() or <Link>.

const NAV = "mercury:navigate";

function subscribe(cb: () => void) {
  window.addEventListener("popstate", cb);
  window.addEventListener(NAV, cb);
  return () => {
    window.removeEventListener("popstate", cb);
    window.removeEventListener(NAV, cb);
  };
}

/** The current route. Re-renders on navigation, Back and Forward. */
export function useRoute(): Route {
  const path = useSyncExternalStore(subscribe, () => location.pathname);
  return useMemo(() => parseRoute(path), [path]);
}

/** The query of the current address (?settings=..., ?panel=...). Re-renders when it changes. */
export function useSearch(): URLSearchParams {
  const search = useSyncExternalStore(subscribe, () => location.search);
  return useMemo(() => new URLSearchParams(search), [search]);
}

/**
 * Change query parameters of the current address and keep the path: a value sets
 * one, null removes it. `replace` keeps Back from returning to the old query.
 */
export function setQuery(patch: Record<string, string | null>, opts?: { replace?: boolean }) {
  const q = new URLSearchParams(location.search);
  for (const [k, v] of Object.entries(patch)) {
    if (v === null) q.delete(k);
    else q.set(k, v);
  }
  const s = q.toString();
  navigate(location.pathname + (s ? `?${s}` : ""), opts);
}

/** Go to a console path (a string or a route). `replace` keeps Back from returning here. */
export function navigate(to: string | Route, opts?: { replace?: boolean }) {
  const path = typeof to === "string" ? to : toPath(to);
  if (path === location.pathname + location.search) return;
  history[opts?.replace ? "replaceState" : "pushState"](null, "", path);
  window.dispatchEvent(new Event(NAV));
}

/**
 * A real link: it keeps right-click, middle-click and ctrl/cmd-click working
 * in the browser, and handles a plain click without reloading the page.
 */
export function Link({ to, onClick, target, ...rest }: { to: string | Route } & AnchorHTMLAttributes<HTMLAnchorElement>) {
  const path = typeof to === "string" ? to : toPath(to);
  return (
    <a
      {...rest}
      href={path}
      target={target}
      onClick={(e: MouseEvent<HTMLAnchorElement>) => {
        onClick?.(e);
        if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || (target && target !== "_self")) return;
        e.preventDefault();
        navigate(path);
      }}
    />
  );
}

/** Sets the tab title to "{title} — Mercury" while the view is shown. */
export function useTitle(title?: string | null) {
  useEffect(() => {
    document.title = title ? `${title} — Mercury` : "Mercury";
  }, [title]);
}
