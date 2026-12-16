// A flow's live room as the editor sees it: the Yjs document, the channel to the server,
// who else is here, and the undo history of this tab only.
import * as Y from "yjs";
import type { FlowGraph } from "../../api";
import { isReady, LOCAL, MERGE, mergeInto, readGraph, REMOTE, roots, seedDoc, writeGraph } from "./doc";
import { b64, Channel, type Hello, type Peer } from "./net";

export type PeerView = {
  session: string;
  name: string;
  color: string;
  canEdit: boolean;
  you: boolean;
  /** Ids of the steps this person has selected. */
  selected: string[];
};
export type Cursor = { session: string; name: string; color: string; x: number; y: number; at: number };

export type RoomEvents = {
  /** The shared document is ready: render this graph. Called once; later changes come through graph(). */
  ready(graph: FlowGraph, name: string): void;
  /** The document changed by someone else, by undo/redo here, or by a merge. */
  graph(graph: FlowGraph, name: string): void;
  peers(list: PeerView[], leader: boolean): void;
  history(): void;
  saved(revision: number): void;
  external(revision: number): void;
  online(on: boolean): void;
  fatal(code: string): void;
};

type Aware = { cursor?: { x: number; y: number } | null; selected?: string[] };

const FLUSH_MS = 50;
const AWARE_MS = 50;
const SOLO_AFTER_MS = 5000;
const SEED_WAIT_MS = 6000;
const COMPACT_COUNT = 150;
const COMPACT_BYTES = 96 * 1024;
const MAX_UPDATE = 250 * 1024;

export type RoomOptions = {
  orbitId: string;
  flowId: string;
  canEdit: boolean;
  /** The saved draft this editor loaded: the base for seeding and for the merge of solo edits. */
  initial: { graph: FlowGraph; name: string; revision: number };
  rev: () => number;
  ev: RoomEvents;
};

export class CollabRoom {
  doc!: Y.Doc;
  undoer!: Y.UndoManager;
  private ch: Channel;
  private o: RoomOptions;
  private ready = false;
  private lineage = false; // our document descends from the room's base
  private online = false;
  private peers = new Map<string, Peer>();
  private aware = new Map<string, { selected: string[]; cursor?: Cursor }>();
  private me = "";
  private lastSeq = 0;
  private pending = { n: 0, bytes: 0 };
  private outbox: Uint8Array[] = [];
  private flushTimer = 0;
  private flushing = false;
  private emitQueued = false;
  private shown?: FlowGraph;
  private myAware: Aware = {};
  private sentAware = "";
  private awareTimer = 0;
  private waitTimer = 0;
  private soloTimer = 0;
  private compactTimer = 0;
  private compacting = false;
  private stopped = false;
  private cursorSubs = new Set<() => void>();

  constructor(o: RoomOptions) {
    this.o = o;
    this.attach(new Y.Doc());
    this.ch = new Channel(o.orbitId, o.flowId, o.rev, {
      hello: (h) => this.onHello(h),
      update: (u) => this.onUpdate(u),
      aware: (a) => this.onAware(a.session, a.data),
      join: (p) => this.onJoin(p),
      leave: (s) => this.onLeave(s),
      saved: (s) => s.session !== this.me && o.ev.saved(s.revision),
      external: (e) => o.ev.external(e.revision),
      online: (on) => this.onOnline(on),
      fatal: (c) => o.ev.fatal(c),
    });
  }

  start() {
    this.ch.start();
    // No answer from the server: edit alone, as a single person would; join the room if it comes back.
    if (this.o.canEdit) this.soloTimer = window.setTimeout(() => !this.ready && this.goSolo(), SOLO_AFTER_MS);
    this.compactTimer = window.setInterval(() => this.maybeCompact(), 5000);
  }

  stop() {
    this.stopped = true;
    window.clearTimeout(this.soloTimer);
    window.clearTimeout(this.flushTimer);
    window.clearTimeout(this.awareTimer);
    window.clearTimeout(this.waitTimer);
    window.clearInterval(this.compactTimer);
    this.ch.stop();
  }

  get session() {
    return this.me;
  }
  get isReady() {
    return this.ready;
  }
  get leader(): boolean {
    if (!this.o.canEdit) return false;
    if (!this.online || !this.me) return true; // alone: save as before
    const editors = [...this.peers.values()].filter((p) => p.can_edit).map((p) => p.session);
    return editors.length === 0 || editors.sort()[0] === this.me;
  }
  get canUndo() {
    return this.undoer.undoStack.length > 0;
  }
  get canRedo() {
    return this.undoer.redoStack.length > 0;
  }

  // ---- the document ----

  private attach(doc: Y.Doc) {
    this.undoer?.destroy();
    this.doc?.destroy();
    this.doc = doc;
    const r = roots(doc);
    this.undoer = new Y.UndoManager([r.nodes, r.edges, r.notes], { trackedOrigins: new Set([LOCAL]), captureTimeout: 1e12 });
    this.undoer.on("stack-item-added", () => this.o.ev.history());
    this.undoer.on("stack-item-popped", () => this.o.ev.history());
    doc.on("update", (u: Uint8Array, origin: unknown) => {
      if (origin === REMOTE) return;
      this.outbox.push(u);
      this.scheduleFlush();
    });
    doc.on("afterTransaction", (tr: Y.Transaction) => {
      // Our own typing is already on screen; a seed is what we built the screen from.
      if (tr.origin === LOCAL || tr.origin === "seed" || !this.ready) return;
      this.queueEmit();
    });
  }

  private queueEmit() {
    if (this.emitQueued) return;
    this.emitQueued = true;
    queueMicrotask(() => {
      this.emitQueued = false;
      if (this.stopped) return;
      const { graph, name } = readGraph(this.doc, this.shown);
      this.shown = graph;
      this.o.ev.graph(graph, name ?? this.o.initial.name);
    });
  }

  /** Writes the editor's graph into the shared document. */
  push(next: FlowGraph, name: string) {
    if (!this.ready || !this.o.canEdit) return;
    writeGraph(this.doc, next, name, LOCAL);
    this.shown = next;
  }

  /** The next change starts a new undo step. */
  stopCapturing() {
    this.undoer.stopCapturing();
  }
  undo() {
    this.undoer.undo();
  }
  redo() {
    this.undoer.redo();
  }

  /** Applies an outside write of the draft (see mergeInto). base is the draft this tab last knew. */
  mergeDraft(base: FlowGraph, theirs: FlowGraph, name: string) {
    if (!this.ready) return;
    mergeInto(this.doc, base, theirs, "doc");
    const meta = roots(this.doc).meta;
    if (meta.get("name") === this.o.initial.name && name !== this.o.initial.name) meta.set("name", name);
  }

  // ---- hello and the first state ----

  private markReady() {
    window.clearTimeout(this.soloTimer);
    window.clearTimeout(this.waitTimer);
    const first = !this.ready;
    this.ready = true;
    const { graph, name } = readGraph(this.doc, this.shown);
    this.shown = graph;
    if (first) this.o.ev.ready(graph, name ?? this.o.initial.name);
    else this.o.ev.graph(graph, name ?? this.o.initial.name);
  }

  private goSolo() {
    if (this.ready || this.stopped) return;
    seedDoc(this.doc, this.o.initial.graph, this.o.initial.name);
    this.outbox = [];
    this.markReady();
  }

  private async onHello(h: Hello) {
    this.me = h.session;
    this.peers = new Map(h.peers.map((p) => [p.session, p]));
    this.aware = new Map();
    for (const [s, a] of Object.entries(h.aware)) this.onAware(s, a, false);
    this.lastSeq = h.seq;
    this.pending = { n: h.updates.length, bytes: h.updates.reduce((n, u) => n + u.data.length * 0.75, 0) };
    window.clearTimeout(this.waitTimer);
    this.publishPeers();
    this.resendAware();

    if (!this.lineage) {
      if (h.seed) {
        if (!this.ready) seedDoc(this.doc, this.o.initial.graph, this.o.initial.name);
        const r = await this.ch.post({ kind: "update", seed: true, data: b64.enc(Y.encodeStateAsUpdate(this.doc)) });
        if (!r.ok) return this.ch.reconnect(); // someone else seeded first: join their base
        this.lineage = true;
        this.outbox = [];
        if (!this.ready) this.markReady();
      } else if (h.seeded) {
        this.adopt(h);
      } else {
        // Someone else is making the base; it arrives as an update, and then we reconnect to get it whole.
        this.waitForSeed();
      }
      return;
    }
    // Reconnecting with a document the room knows.
    if (!h.seeded) {
      if (h.seed) {
        const r = await this.ch.post({ kind: "update", seed: true, data: b64.enc(Y.encodeStateAsUpdate(this.doc)) });
        if (!r.ok) return this.ch.reconnect();
        this.outbox = [];
      } else {
        this.lineage = false; // the room was reset: take the new base when it comes
        this.waitForSeed();
      }
      return;
    }
    const known = new Y.Doc();
    for (const u of h.updates) Y.applyUpdate(known, b64.dec(u.data));
    for (const u of h.updates) Y.applyUpdate(this.doc, b64.dec(u.data), REMOTE);
    const missing = Y.encodeStateAsUpdate(this.doc, Y.encodeStateVector(known));
    known.destroy();
    this.outbox = [];
    if (this.o.canEdit && missing.length > 2) this.outbox.push(missing);
    this.flushNow();
  }

  /** Builds our document from the room's stored updates, keeping edits made while alone. */
  private adopt(h: Hello) {
    const solo = this.ready ? readGraph(this.doc).graph : null;
    const fresh = new Y.Doc();
    for (const u of h.updates) Y.applyUpdate(fresh, b64.dec(u.data), REMOTE);
    this.attach(fresh);
    this.lineage = true;
    this.outbox = [];
    if (solo && this.o.canEdit) {
      mergeInto(this.doc, this.o.initial.graph, solo, "theirs", MERGE);
      this.flushNow();
    }
    if (isReady(this.doc)) this.markReady();
    else this.waitForSeed();
  }

  private waitForSeed() {
    window.clearTimeout(this.waitTimer);
    this.waitTimer = window.setTimeout(() => !this.stopped && this.ch.reconnect(), SEED_WAIT_MS);
  }

  // ---- updates ----

  private onUpdate(u: { seq: number; session: string; data: string }) {
    this.lastSeq = Math.max(this.lastSeq, u.seq);
    this.pending.n++;
    this.pending.bytes += u.data.length * 0.75;
    if (!this.lineage) {
      // The base was just sent by someone: reconnect to receive it whole.
      if (u.session !== this.me) this.ch.reconnect();
      return;
    }
    if (u.session === this.me) return;
    Y.applyUpdate(this.doc, b64.dec(u.data), REMOTE);
    if (!this.ready && isReady(this.doc)) this.markReady();
  }

  private scheduleFlush() {
    if (this.flushTimer) return;
    this.flushTimer = window.setTimeout(() => {
      this.flushTimer = 0;
      void this.flushNow();
    }, FLUSH_MS);
  }

  /** Sends what is queued as one update. keepalive lets it outlive the page. */
  async flushNow(keepalive = false) {
    window.clearTimeout(this.flushTimer);
    this.flushTimer = 0;
    if (this.flushing) return this.scheduleFlush();
    if (!this.o.canEdit || !this.lineage || !this.online || !this.outbox.length) return;
    const batch = this.outbox;
    this.outbox = [];
    const merged = batch.length === 1 ? batch[0] : Y.mergeUpdates(batch);
    this.flushing = true;
    try {
      const body = { kind: "update", data: b64.enc(merged) };
      const r = merged.length > MAX_UPDATE ? await this.ch.post({ kind: "compact", covers: this.lastSeq, data: b64.enc(Y.encodeStateAsUpdate(this.doc)) }) : await this.ch.post(body, keepalive);
      if (!r.ok) {
        if (r.code === "collab_compact") {
          this.outbox.unshift(merged);
          await this.compact();
        } else if (r.status === 410 || r.status === 0) {
          // The session is gone or the network dropped: the new hello sends the difference.
          this.ch.reconnect();
        } else if (r.status >= 500 || r.status === 429) {
          this.outbox.unshift(merged);
          window.setTimeout(() => this.scheduleFlush(), 1000);
        }
      }
    } finally {
      this.flushing = false;
      if (this.outbox.length) this.scheduleFlush();
    }
  }

  private maybeCompact() {
    if (this.leader && this.ready && this.lineage && (this.pending.n > COMPACT_COUNT || this.pending.bytes > COMPACT_BYTES)) void this.compact();
  }

  /** Replaces the room's stored updates up to what we have with one state. */
  async compact() {
    if (this.compacting || !this.o.canEdit || !this.lineage || this.lastSeq === 0) return;
    this.compacting = true;
    try {
      const r = await this.ch.post({ kind: "compact", covers: this.lastSeq, data: b64.enc(Y.encodeStateAsUpdate(this.doc)) });
      if (r.ok) this.pending = { n: 0, bytes: 0 };
    } finally {
      this.compacting = false;
    }
  }

  // ---- presence ----

  private onOnline(on: boolean) {
    this.online = on;
    this.o.ev.online(on);
    if (!on) this.publishPeers();
  }

  private onJoin(p: Peer) {
    this.peers.set(p.session, p);
    this.publishPeers();
    this.resendAware(true);
  }

  private onLeave(s: string) {
    this.peers.delete(s);
    this.aware.delete(s);
    this.publishPeers();
    this.notifyCursors();
  }

  private onAware(session: string, data: unknown, publish = true) {
    if (session === this.me) return;
    const a = (data ?? {}) as Aware;
    const cur = this.aware.get(session) ?? { selected: [] };
    const sel = Array.isArray(a.selected) ? a.selected.filter((x) => typeof x === "string").slice(0, 100) : cur.selected;
    let cursor = cur.cursor;
    const p = this.peers.get(session);
    if ("cursor" in a) {
      cursor = a.cursor && p && typeof a.cursor.x === "number" ? { session, name: p.name, color: p.color, x: a.cursor.x, y: a.cursor.y, at: Date.now() } : undefined;
    }
    const selChanged = sel.join("\0") !== cur.selected.join("\0");
    this.aware.set(session, { selected: sel, cursor });
    if (publish) {
      if (selChanged) this.publishPeers();
      this.notifyCursors();
    }
  }

  private publishPeers() {
    const list: PeerView[] = [...this.peers.values()]
      .sort((a, b) => (a.session < b.session ? -1 : 1))
      .map((p) => ({ session: p.session, name: p.name, color: p.color, canEdit: p.can_edit, you: p.session === this.me, selected: this.aware.get(p.session)?.selected ?? [] }));
    this.o.ev.peers(list, this.leader);
  }

  /** Cursors of others, for the canvas layer. */
  cursors(): Cursor[] {
    const out: Cursor[] = [];
    for (const a of this.aware.values()) if (a.cursor) out.push(a.cursor);
    return out;
  }
  subscribeCursors(fn: () => void) {
    this.cursorSubs.add(fn);
    return () => void this.cursorSubs.delete(fn);
  }
  private notifyCursors() {
    for (const f of this.cursorSubs) f();
  }

  /** Tells the others where our pointer and selection are (about 20 messages a second at most). */
  setAware(a: Aware) {
    this.myAware = { ...this.myAware, ...a };
    if (this.awareTimer || !this.online) return;
    this.awareTimer = window.setTimeout(() => {
      this.awareTimer = 0;
      void this.sendAware();
    }, AWARE_MS);
  }

  private resendAware(force = false) {
    if (force) this.sentAware = "";
    this.setAware({});
  }

  private async sendAware() {
    const body = JSON.stringify(this.myAware);
    if (body === this.sentAware || !this.online) return;
    this.sentAware = body;
    const r = await this.ch.post({ kind: "aware", aware: this.myAware });
    if (!r.ok && r.status === 410) this.ch.reconnect();
  }
}
