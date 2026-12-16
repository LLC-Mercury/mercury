import { api } from "./api";
import { safeNext } from "./router/routes";

export type SignInMeta = Awaited<ReturnType<typeof api.meta>>;

let cache: SignInMeta | null = null;
let pending: Promise<SignInMeta | null> | null = null;

/** The server's public settings, fetched once and kept for the sign-in screens. */
export function loadMeta(): Promise<SignInMeta | null> {
  if (cache) return Promise.resolve(cache);
  pending ??= api
    .meta()
    .then((m) => (cache = m))
    .catch(() => null)
    .finally(() => {
      pending = null;
    });
  return pending;
}

export const cachedMeta = () => cache;

/** Where single sign-on should return to: an invite or app page the person came for. */
export function ssoStartURL(base: string): string {
  // The server only brings back invites and app pages; a console page waits here.
  const here = safeNext(location.pathname);
  try {
    if (here) sessionStorage.setItem(RETURN_KEY, here);
    else sessionStorage.removeItem(RETURN_KEY);
  } catch {
    /* storage may be off: sign-in then lands on the orbit list */
  }
  const next = /^\/(invite|c)\/[A-Za-z0-9_-]+$/.test(location.pathname) ? location.pathname : "";
  return next ? `${base}?next=${encodeURIComponent(next)}` : base;
}

const RETURN_KEY = "mercury:return";

/** The console page a single sign-on round trip started from, once; null if none or it is not safe. */
export function takeSignInReturn(): string | null {
  try {
    const v = sessionStorage.getItem(RETURN_KEY);
    sessionStorage.removeItem(RETURN_KEY);
    // Only right after the server sent the person back to the root.
    return location.pathname === "/" ? safeNext(v) : null;
  } catch {
    return null;
  }
}
