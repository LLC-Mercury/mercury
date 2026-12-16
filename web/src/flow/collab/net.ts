// The wire side of collaboration: the room's Server-Sent Events down, POST up.
import { ApiError, currentToken, readResponse, refresh } from "../../api";

export type Peer = { session: string; account: string; name: string; color: string; can_edit: boolean };
export type StoredUpdate = { seq: number; data: string };
export type Hello = {
  session: string;
  color: string;
  peers: Peer[];
  aware: Record<string, unknown>;
  seq: number;
  updates: StoredUpdate[];
  seeded: boolean;
  seed: boolean;
  revision: number;
};

export type Handlers = {
  hello(h: Hello): void;
  update(u: { seq: number; session: string; data: string }): void;
  aware(a: { session: string; data: unknown }): void;
  join(p: Peer): void;
  leave(session: string): void;
  saved(s: { revision: number; session: string }): void;
  external(e: { revision: number }): void;
  online(on: boolean): void;
  /** The room is full or the flow is gone: do not retry. */
  fatal(code: string): void;
};

export const b64 = {
  enc(u: Uint8Array): string {
    let s = "";
    for (let i = 0; i < u.length; i += 0x8000) s += String.fromCharCode(...u.subarray(i, i + 0x8000));
    return btoa(s);
  },
  dec(s: string): Uint8Array {
    const bin = atob(s);
    const out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out;
  },
};

/** fetchAuthed sends a request with the access token, refreshing it once on a 401. */
export async function fetchAuthed(path: string, init: RequestInit & { headers?: Record<string, string> } = {}): Promise<Response> {
  const go = () => {
    const headers: Record<string, string> = { ...(init.headers ?? {}) };
    const tok = currentToken();
    if (tok) headers["Authorization"] = `Bearer ${tok}`;
    return fetch(path, { ...init, headers, credentials: "same-origin" });
  };
  let res = await go();
  if (res.status === 401 && currentToken() !== null) {
    if (await refresh()) res = await go();
  }
  return res;
}

const base = (orbitId: string, flowId: string) => `/api/v1/orbits/${orbitId}/flows/${flowId}/collab`;

/** Channel keeps the stream open (reconnecting with backoff) and posts messages. */
export class Channel {
  session = "";
  private stopped = false;
  private ctrl: AbortController | null = null;

  constructor(
    private orbitId: string,
    private flowId: string,
    private rev: () => number,
    private h: Handlers,
  ) {}

  start() {
    this.stopped = false;
    void this.loop();
  }

  stop() {
    this.stopped = true;
    this.ctrl?.abort();
  }

  /** reconnect drops the stream and opens a new one (a new session, the whole state again). */
  reconnect() {
    this.ctrl?.abort();
  }

  private async loop() {
    let delay = 500;
    while (!this.stopped) {
      this.ctrl = new AbortController();
      try {
        const res = await fetchAuthed(`${base(this.orbitId, this.flowId)}?rev=${this.rev()}`, {
          headers: { Accept: "text/event-stream" },
          signal: this.ctrl.signal,
        });
        if (res.status === 429 || res.status === 403 || res.status === 404) {
          const body = await res.json().catch(() => null);
          return this.h.fatal(body?.error?.code ?? String(res.status));
        }
        if (!res.ok || !res.body) throw new Error(String(res.status));
        delay = 500;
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
              if (line.startsWith("event: ")) type = line.slice(7);
              else if (line.startsWith("data: ")) data += line.slice(6);
            }
            if (data) this.dispatch(type, JSON.parse(data));
          }
        }
      } catch {
        if (this.stopped) return;
      }
      if (this.stopped) return;
      this.session = "";
      this.h.online(false);
      await new Promise((r) => setTimeout(r, delay));
      delay = Math.min(delay * 2, 10000);
    }
  }

  private dispatch(type: string, d: any) {
    switch (type) {
      case "hello":
        this.session = d.session;
        this.h.online(true);
        this.h.hello({ ...d, peers: d.peers ?? [], updates: d.updates ?? [], aware: d.aware ?? {} });
        break;
      case "update":
        this.h.update(d);
        break;
      case "aware":
        this.h.aware(d);
        break;
      case "join":
        this.h.join(d);
        break;
      case "leave":
        this.h.leave(d.session);
        break;
      case "saved":
        this.h.saved(d);
        break;
      case "external":
        this.h.external(d);
        break;
    }
  }

  /** post sends one message; it resolves with the status and error code. */
  async post(body: Record<string, unknown>, keepalive = false): Promise<{ ok: boolean; status: number; code?: string }> {
    if (!this.session) return { ok: false, status: 0, code: "offline" };
    try {
      const res = await fetchAuthed(base(this.orbitId, this.flowId), {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ session: this.session, ...body }),
        keepalive,
      });
      if (res.ok) return { ok: true, status: res.status };
      const e = await res.json().catch(() => null);
      return { ok: false, status: res.status, code: e?.error?.code };
    } catch {
      return { ok: false, status: 0, code: "network" };
    }
  }
}

/** saveDraft saves the draft; the room learns it was one of its own people who saved. */
export async function saveDraft<T>(orbitId: string, flowId: string, session: string, body: unknown): Promise<T> {
  const res = await fetchAuthed(`/api/v1/orbits/${orbitId}/flows/${flowId}`, {
    method: "PATCH",
    headers: { "Content-Type": "application/json", ...(session ? { "X-Collab-Session": session } : {}) },
    body: JSON.stringify(body),
  });
  return readResponse<T>(res);
}

export { ApiError };
