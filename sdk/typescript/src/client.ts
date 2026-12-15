import { MercuryError, errorFromResponse } from "./errors.js";
import { readSSE, type SSEMessage } from "./sse.js";
import type {
  AppInfo,
  ChatEvent,
  ChatResult,
  Conversation,
  FlowEvent,
  Message,
  NodeEvent,
  RunResult,
  Step,
} from "./types.js";

type FetchLike = (input: string, init?: RequestInit) => Promise<Response>;

export interface MercuryOptions {
  /** Server root, e.g. "https://mercury.example.com" (without /api/v1). */
  baseUrl: string;
  /** An assistant key (mk-…) or a flow key (mf-…). */
  apiKey: string;
  /** A fetch implementation; the global fetch by default. */
  fetch?: FetchLike;
  /** Extra headers sent with every request. */
  headers?: Record<string, string>;
}

/** Options every call accepts. */
export interface CallOptions {
  /** Aborts the request. For streams it also stops the work on the server. */
  signal?: AbortSignal;
}

export interface ChatParams extends CallOptions {
  /** The question. */
  query: string;
  /** Your end user's ID (1-200 characters): conversations are kept per user. */
  user: string;
  /** Continue this conversation; omit to start a new one. */
  conversationId?: string;
  /** Values for the instruction's {{variables}} (used when a conversation starts). */
  inputs?: Record<string, string>;
}

export interface UserParams extends CallOptions {
  user: string;
}

export interface ConversationParams extends UserParams {
  conversationId: string;
}

export interface RunParams extends CallOptions {
  /** Values for the fields of the flow's Start step. */
  inputs?: Record<string, unknown>;
  /** End user's ID (up to 120 characters). Required for chat flows. */
  user?: string;
  /** The question; required for chat flows. */
  query?: string;
  /** Continue this conversation of a chat flow. */
  conversationId?: string;
}

interface RequestSpec {
  method: string;
  path: string;
  query?: Record<string, string>;
  body?: Record<string, unknown>;
  signal?: AbortSignal | undefined;
  stream?: boolean;
}

/** Client for the Mercury Service API. */
export class Mercury {
  readonly baseUrl: string;
  readonly assistant: Assistant;
  readonly flows: Flows;
  private readonly apiKey: string;
  private readonly fetchImpl: FetchLike;
  private readonly headers: Record<string, string>;

  constructor(opts: MercuryOptions) {
    if (!opts || !opts.baseUrl) throw new TypeError("Mercury: baseUrl is required");
    if (!opts.apiKey) throw new TypeError("Mercury: apiKey is required");
    this.baseUrl = opts.baseUrl.replace(/\/+$/, "");
    this.apiKey = opts.apiKey;
    const f = opts.fetch ?? (globalThis.fetch as FetchLike | undefined);
    if (!f) throw new TypeError("Mercury: no global fetch; pass the fetch option");
    this.fetchImpl = (input, init) => f(input, init);
    this.headers = { ...(opts.headers ?? {}) };
    this.assistant = new Assistant(this);
    this.flows = new Flows(this);
  }

  /** @internal Sends a request and returns the response when it is a success. */
  async _request(spec: RequestSpec): Promise<Response> {
    let url = this.baseUrl + spec.path;
    if (spec.query) {
      const q = new URLSearchParams(spec.query).toString();
      if (q) url += "?" + q;
    }
    const headers: Record<string, string> = {
      ...this.headers,
      Authorization: `Bearer ${this.apiKey}`,
      Accept: spec.stream ? "text/event-stream" : "application/json",
    };
    const init: RequestInit = { method: spec.method, headers };
    if (spec.body !== undefined) {
      headers["Content-Type"] = "application/json";
      init.body = JSON.stringify(spec.body);
    }
    if (spec.signal) init.signal = spec.signal;
    let res: Response;
    try {
      res = await this.fetchImpl(url, init);
    } catch (err) {
      if (spec.signal?.aborted) throw err;
      throw new MercuryError({
        status: 0,
        code: "network_error",
        message: `request to ${url} failed: ${(err as Error)?.message ?? String(err)}`,
        cause: err,
      });
    }
    if (!res.ok) throw await errorFromResponse(res);
    return res;
  }

  /** @internal */
  async _json<T>(spec: RequestSpec): Promise<T> {
    const res = await this._request(spec);
    if (res.status === 204) return undefined as T;
    return (await res.json()) as T;
  }

  /** @internal Opens an SSE stream; the controller aborts it. */
  async _stream(spec: RequestSpec): Promise<{ res: Response; controller: AbortController }> {
    const controller = new AbortController();
    const outer = spec.signal;
    if (outer) {
      if (outer.aborted) controller.abort(outer.reason);
      else outer.addEventListener("abort", () => controller.abort(outer.reason), { once: true });
    }
    const res = await this._request({ ...spec, signal: controller.signal, stream: true });
    if (!res.body) {
      throw new MercuryError({ status: res.status, code: "stream_interrupted", message: "the response has no body" });
    }
    return { res, controller };
  }
}

function compact(o: Record<string, unknown>): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(o)) if (v !== undefined) out[k] = v;
  return out;
}

function parseData(msg: SSEMessage): Record<string, unknown> {
  try {
    const v = JSON.parse(msg.data) as unknown;
    return v !== null && typeof v === "object" ? (v as Record<string, unknown>) : {};
  } catch {
    throw new MercuryError({
      status: 0,
      code: "bad_event",
      message: `the server sent an event that is not JSON: ${msg.event}`,
    });
  }
}

/**
 * EventStream is an async iterable of typed events. Iterate it once.
 * `abort()` closes the connection: iteration then ends without an error.
 */
export class EventStream<E extends { type: string }> implements AsyncIterable<E> {
  /** Aborted when the stream is closed by `abort()` or the caller's signal. */
  readonly signal: AbortSignal;
  private readonly controller: AbortController;
  private readonly res: Response;
  private used = false;
  private terminal = false;

  /** @internal */
  constructor(
    res: Response,
    controller: AbortController,
    private readonly map: (msg: SSEMessage) => E | undefined,
    private readonly terminalTypes: string[],
  ) {
    this.res = res;
    this.controller = controller;
    this.signal = controller.signal;
  }

  /** Closes the connection. */
  abort(): void {
    this.controller.abort();
  }

  async *[Symbol.asyncIterator](): AsyncIterator<E> {
    if (this.used) throw new Error("Mercury: a stream can be iterated only once");
    this.used = true;
    const body = this.res.body as ReadableStream<Uint8Array>;
    try {
      for await (const msg of readSSE(body)) {
        const ev = this.map(msg);
        if (!ev) continue; // an event this version does not know
        if (this.terminalTypes.includes(ev.type)) this.terminal = true;
        this.observe(ev);
        yield ev;
      }
      if (!this.terminal && !this.signal.aborted) {
        throw new MercuryError({
          status: 0,
          code: "stream_interrupted",
          message: "the stream ended before the final event",
        });
      }
    } catch (err) {
      if (this.signal.aborted) return;
      if (err instanceof MercuryError) throw err;
      throw new MercuryError({
        status: 0,
        code: "stream_interrupted",
        message: `the stream broke: ${(err as Error)?.message ?? String(err)}`,
        cause: err,
      });
    } finally {
      // Closes the connection when the caller stopped early (break, throw).
      if (!this.terminal && !this.signal.aborted) this.controller.abort();
    }
  }

  /** @internal Hook for subclasses to remember IDs. */
  protected observe(_ev: E): void {}
}

/** A streaming assistant turn. */
export class ChatStream extends EventStream<ChatEvent> {
  /** Known after the `start` event. */
  conversationId?: string;
  messageId?: string;

  protected override observe(ev: ChatEvent): void {
    if (ev.type === "start") {
      this.conversationId = ev.conversation_id;
      this.messageId = ev.message_id;
    }
  }

  /**
   * Reads the rest of the stream and returns the finished turn with the
   * whole answer text. Throws MercuryError when the turn failed.
   */
  async final(): Promise<ChatResult> {
    let text = "";
    let result: ChatResult | undefined;
    let failure: { code: string; message: string } | undefined;
    for await (const ev of this) {
      if (ev.type === "delta") text += ev.text;
      else if (ev.type === "step" && ev.step.kind === "thought") text = "";
      else if (ev.type === "end") result = ev.result;
      else if (ev.type === "error") failure = ev;
    }
    if (failure) throw new MercuryError({ status: 0, code: failure.code, message: failure.message });
    if (!result) throw new MercuryError({ status: 0, code: "aborted", message: "the stream was aborted" });
    return { ...result, answer: text };
  }
}

/** A streaming flow run. */
export class FlowStream extends EventStream<FlowEvent> {
  /** Known after the `start` event. */
  runId?: string;
  conversationId?: string;
  private readonly flows: Flows;

  /** @internal */
  constructor(res: Response, controller: AbortController, flows: Flows) {
    super(res, controller, mapFlowEvent, ["done", "error"]);
    this.flows = flows;
  }

  protected override observe(ev: FlowEvent): void {
    if (ev.type === "start") {
      this.runId = ev.run_id;
      if (ev.conversation_id) this.conversationId = ev.conversation_id;
    }
  }

  /**
   * Asks the server to stop the run. Keep iterating: a `done` event with
   * status "stopped" follows. (Aborting the stream also stops the run.)
   */
  async stop(opts: CallOptions = {}): Promise<void> {
    if (!this.runId) throw new Error("Mercury: the run has not started yet");
    await this.flows.stop(this.runId, opts);
  }

  /** Reads the rest of the stream and returns the run's result. */
  async final(): Promise<RunResult> {
    let result: RunResult | undefined;
    let failure: { code: string; message: string } | undefined;
    for await (const ev of this) {
      if (ev.type === "done") result = ev.result;
      else if (ev.type === "error") failure = ev;
    }
    if (failure) throw new MercuryError({ status: 0, code: failure.code, message: failure.message });
    if (!result) throw new MercuryError({ status: 0, code: "aborted", message: "the stream was aborted" });
    return result;
  }
}

function str(v: unknown): string {
  return typeof v === "string" ? v : "";
}

function mapChatEvent(msg: SSEMessage): ChatEvent | undefined {
  switch (msg.event) {
    case "start": {
      const d = parseData(msg);
      return { type: "start", conversation_id: str(d.conversation_id), message_id: str(d.message_id) };
    }
    case "message":
      return { type: "delta", text: str(parseData(msg).delta) };
    case "step":
      return { type: "step", step: parseData(msg) as unknown as Step };
    case "message_end":
      return { type: "end", result: parseData(msg) as unknown as ChatResult };
    case "error": {
      const d = parseData(msg);
      return { type: "error", code: str(d.code) || "internal", message: str(d.message) };
    }
    default:
      return undefined;
  }
}

function mapFlowEvent(msg: SSEMessage): FlowEvent | undefined {
  switch (msg.event) {
    case "start": {
      const d = parseData(msg);
      return { type: "start", run_id: str(d.run_id), conversation_id: str(d.conversation_id) };
    }
    case "node":
      return { type: "node", node: parseData(msg) as unknown as NodeEvent };
    case "message":
      return { type: "delta", text: str(parseData(msg).delta) };
    case "done":
      return { type: "done", result: parseData(msg) as unknown as RunResult };
    case "error": {
      const d = parseData(msg);
      return { type: "error", code: str(d.code) || "internal", message: str(d.message) };
    }
    default:
      return undefined;
  }
}

const SERVICE = "/api/v1/service";

/** A published assistant, called with its mk- key. */
export class Assistant {
  /** @internal */
  constructor(private readonly client: Mercury) {}

  /** Name, greeting and the variables the assistant expects. */
  info(opts: CallOptions = {}): Promise<AppInfo> {
    return this.client._json<AppInfo>({ method: "GET", path: SERVICE + "/app", signal: opts.signal });
  }

  /** Asks and waits for the whole answer. */
  chat(p: ChatParams): Promise<ChatResult> {
    return this.client._json<ChatResult>({
      method: "POST",
      path: SERVICE + "/chat",
      body: chatBody(p, false),
      signal: p.signal,
    });
  }

  /**
   * Asks and streams the answer. Errors found before the answer starts
   * (bad key, validation, rate limit) are thrown here as MercuryError.
   * There is no separate stop call: `abort()` closes the connection, which
   * stops generation; the partial answer is kept with status "stopped".
   */
  async stream(p: ChatParams): Promise<ChatStream> {
    const { res, controller } = await this.client._stream({
      method: "POST",
      path: SERVICE + "/chat",
      body: chatBody(p, true),
      signal: p.signal,
    });
    return new ChatStream(res, controller, mapChatEvent, ["end", "error"]);
  }

  /** The end user's conversations, newest first. */
  async conversations(p: UserParams): Promise<Conversation[]> {
    const r = await this.client._json<{ data: Conversation[] }>({
      method: "GET",
      path: SERVICE + "/conversations",
      query: { user: p.user },
      signal: p.signal,
    });
    return r.data;
  }

  /** The messages of one of the end user's conversations. */
  async messages(p: ConversationParams): Promise<Message[]> {
    const r = await this.client._json<{ data: Message[] }>({
      method: "GET",
      path: `${SERVICE}/conversations/${encodeURIComponent(p.conversationId)}/messages`,
      query: { user: p.user },
      signal: p.signal,
    });
    return r.data;
  }

  /** Deletes one of the end user's conversations. */
  async deleteConversation(p: ConversationParams): Promise<void> {
    await this.client._json<void>({
      method: "DELETE",
      path: `${SERVICE}/conversations/${encodeURIComponent(p.conversationId)}`,
      query: { user: p.user },
      signal: p.signal,
    });
  }
}

function chatBody(p: ChatParams, stream: boolean): Record<string, unknown> {
  return compact({
    query: p.query,
    user: p.user,
    conversation_id: p.conversationId,
    inputs: p.inputs,
    stream,
  });
}

function runBody(p: RunParams, stream: boolean): Record<string, unknown> {
  return compact({
    inputs: p.inputs,
    query: p.query,
    conversation_id: p.conversationId,
    user: p.user,
    stream,
  });
}

/** A published flow, called with its mf- key. */
export class Flows {
  /** @internal */
  constructor(private readonly client: Mercury) {}

  /** Runs the flow's live version and waits for the result. */
  run(p: RunParams = {}): Promise<RunResult> {
    return this.client._json<RunResult>({
      method: "POST",
      path: SERVICE + "/flows/run",
      body: runBody(p, false),
      signal: p.signal,
    });
  }

  /**
   * Runs the flow and streams its progress. Errors found before the run
   * starts are thrown here as MercuryError. Aborting the stream stops the run.
   */
  async stream(p: RunParams = {}): Promise<FlowStream> {
    const { res, controller } = await this.client._stream({
      method: "POST",
      path: SERVICE + "/flows/run",
      body: runBody(p, true),
      signal: p.signal,
    });
    return new FlowStream(res, controller, this);
  }

  /** Stops a running run. A run that already finished gives a 404 MercuryError. */
  async stop(runId: string, opts: CallOptions = {}): Promise<void> {
    await this.client._json<void>({
      method: "POST",
      path: `${SERVICE}/flows/runs/${encodeURIComponent(runId)}/stop`,
      signal: opts.signal,
    });
  }
}
