// Mercury API client.
// The access token lives only in memory. The refresh token is an HttpOnly cookie;
// refresh and logout echo the readable CSRF cookie in X-CSRF-Token.

export type Account = { id: string; email: string; name: string; locale: "ru" | "en"; created_at: string };
export type Orbit = { id: string; name: string; plan: string; role: Role; created_at: string };
export type Member = { account_id: string; email: string; name: string; role: Role; joined_at: string };
export type Role = "owner" | "admin" | "editor" | "viewer";
export type Invite = { id: string; orbit_id: string; email: string; role: Role; invited_by: string; expires_at: string; created_at: string };
export type InvitePreview = { orbit_name: string; inviter_name: string; email: string; role: Role; expires_at: string };

type Session = { access_token: string; access_expires_at: string; account: Account };

export class ApiError extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
    public field?: string,
    public reason?: string,
  ) {
    super(message);
  }
}

let accessToken: string | null = null;
let onSignedOut: () => void = () => {};

export function setSignedOutHandler(fn: () => void) {
  onSignedOut = fn;
}

function csrfToken(): string {
  const m = document.cookie.match(/(?:^|;\s*)mercury_csrf=([^;]+)/);
  return m ? decodeURIComponent(m[1]) : "";
}

async function raw(method: string, path: string, body?: unknown, extra: Record<string, string> = {}): Promise<Response> {
  const headers: Record<string, string> = { ...extra };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  if (accessToken) headers["Authorization"] = `Bearer ${accessToken}`;
  return fetch(path, {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
    credentials: "same-origin",
  });
}

async function parse<T>(res: Response): Promise<T> {
  if (res.status === 204) return undefined as T;
  const data = await res.json().catch(() => null);
  if (!res.ok) {
    const e = data?.error ?? {};
    throw new ApiError(res.status, e.code ?? "unknown", e.message ?? res.statusText, e.field, e.reason);
  }
  return data as T;
}

let refreshing: Promise<Account | null> | null = null;

// refresh rotates the session. Tabs share one refresh token, so a Web Lock makes
// them take turns; otherwise two tabs would spend the same token and trip reuse detection.
export function refresh(): Promise<Account | null> {
  if (refreshing) return refreshing;
  const run = async () => {
    // No CSRF cookie means no session cookie either: skip a request that can only fail.
    if (!csrfToken()) {
      accessToken = null;
      return null;
    }
    const res = await raw("POST", "/api/v1/auth/refresh", {}, { "X-CSRF-Token": csrfToken() });
    if (!res.ok) {
      accessToken = null;
      return null;
    }
    const s = await parse<Session>(res);
    accessToken = s.access_token;
    return s.account;
  };
  refreshing = (navigator.locks ? navigator.locks.request("mercury-refresh", run) : run()).finally(() => {
    refreshing = null;
  });
  return refreshing;
}

async function call<T>(method: string, path: string, body?: unknown): Promise<T> {
  let res = await raw(method, path, body);
  if (res.status === 401 && accessToken !== null) {
    const acc = await refresh();
    if (!acc) {
      onSignedOut();
      throw new ApiError(401, "session_expired", "Session expired");
    }
    res = await raw(method, path, body);
  }
  return parse<T>(res);
}

async function startSession(path: string, body: unknown): Promise<Account> {
  const s = await parse<Session>(await raw("POST", path, body));
  accessToken = s.access_token;
  return s.account;
}

export const api = {
  meta: () => call<{ name: string; version: string; allow_signup: boolean }>("GET", "/api/v1/meta"),
  register: (b: { email: string; password: string; name: string; locale: string }) => startSession("/api/v1/auth/register", b),
  login: (b: { email: string; password: string }) => startSession("/api/v1/auth/login", b),
  logout: async () => {
    await raw("POST", "/api/v1/auth/logout", {}, { "X-CSRF-Token": csrfToken() }).catch(() => undefined);
    accessToken = null;
  },
  orbits: () => call<{ data: Orbit[] }>("GET", "/api/v1/orbits").then((r) => r.data),
  createOrbit: (name: string) => call<Orbit>("POST", "/api/v1/orbits", { name }),
  members: (orbitId: string) => call<{ data: Member[] }>("GET", `/api/v1/orbits/${orbitId}/members`).then((r) => r.data),
  changeRole: (orbitId: string, accountId: string, role: Role) =>
    call<void>("PATCH", `/api/v1/orbits/${orbitId}/members/${accountId}`, { role }),
  removeMember: (orbitId: string, accountId: string) => call<void>("DELETE", `/api/v1/orbits/${orbitId}/members/${accountId}`),
  invites: (orbitId: string) => call<{ data: Invite[] }>("GET", `/api/v1/orbits/${orbitId}/invites`).then((r) => r.data),
  createInvite: (orbitId: string, email: string, role: Role) =>
    call<{ invite: Invite; url: string }>("POST", `/api/v1/orbits/${orbitId}/invites`, { email, role }),
  revokeInvite: (orbitId: string, inviteId: string) => call<void>("DELETE", `/api/v1/orbits/${orbitId}/invites/${inviteId}`),
  previewInvite: (token: string) => call<InvitePreview>("GET", `/api/v1/invites/${encodeURIComponent(token)}`),
  acceptInvite: (token: string) => call<Orbit>("POST", `/api/v1/invites/${encodeURIComponent(token)}/accept`),
};

// streamOrbit opens the orbit's SSE stream with fetch (EventSource cannot send the
// Authorization header) and reconnects with Last-Event-ID until stopped.
export function streamOrbit(
  orbitId: string,
  onEvent: (type: string, data: unknown) => void,
  onStatus: (live: boolean) => void,
): () => void {
  let stopped = false;
  let lastId = "";
  const ctrl = new AbortController();

  const loop = async () => {
    let delay = 1000;
    while (!stopped) {
      try {
        const headers: Record<string, string> = { Accept: "text/event-stream" };
        if (accessToken) headers["Authorization"] = `Bearer ${accessToken}`;
        if (lastId) headers["Last-Event-ID"] = lastId;
        const res = await fetch(`/api/v1/orbits/${orbitId}/events`, { headers, signal: ctrl.signal });
        if (res.status === 401) {
          if (!(await refresh())) return onSignedOut();
          continue;
        }
        if (!res.ok || !res.body) throw new Error(String(res.status));
        onStatus(true);
        delay = 1000;
        const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
        let buf = "";
        for (;;) {
          const { value, done } = await reader.read();
          if (done) break;
          buf += value;
          let i: number;
          while ((i = buf.indexOf("\n\n")) >= 0) {
            const chunk = buf.slice(0, i);
            buf = buf.slice(i + 2);
            let type = "message";
            let data = "";
            for (const line of chunk.split("\n")) {
              if (line.startsWith("id: ")) lastId = line.slice(4);
              else if (line.startsWith("event: ")) type = line.slice(7);
              else if (line.startsWith("data: ")) data += line.slice(6);
            }
            if (data) onEvent(type, JSON.parse(data));
          }
        }
      } catch {
        if (stopped) return;
      }
      onStatus(false);
      await new Promise((r) => setTimeout(r, delay));
      delay = Math.min(delay * 2, 30000);
    }
  };
  loop();
  return () => {
    stopped = true;
    ctrl.abort();
  };
}
