import { api } from "./api";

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
  const next = /^\/(invite|c)\/[A-Za-z0-9_-]+$/.test(location.pathname) ? location.pathname : "";
  return next ? `${base}?next=${encodeURIComponent(next)}` : base;
}
