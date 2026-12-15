/** The error object the server sends: `{"error": {...}}`. */
export interface APIErrorBody {
  code: string;
  message: string;
  /** For `validation` errors: the request field at fault, e.g. "user" or "inputs.text". */
  field?: string;
  /** For `validation` errors: why, e.g. "required" or "too_long". */
  reason?: string;
  /** Anything else the server added (for example `issues` of `flow_invalid`). */
  [extra: string]: unknown;
}

/**
 * MercuryError is every failure the client reports: an HTTP error from the
 * server, an `error` event that broke a stream, or a network problem
 * (status 0, code "network_error" or "stream_interrupted").
 */
export class MercuryError extends Error {
  override readonly name = "MercuryError";
  /** HTTP status; 0 when no response was received. */
  readonly status: number;
  /** Machine-readable code, e.g. "invalid_api_key", "validation", "rate_limited". */
  readonly code: string;
  /** For validation errors: the request field at fault. */
  readonly field?: string;
  /** For validation errors: why the field was rejected. */
  readonly reason?: string;
  /** Seconds to wait before retrying, from the Retry-After header (429 and 503). */
  readonly retryAfter?: number;
  /** The whole error object the server sent, if any. */
  readonly body?: APIErrorBody;

  constructor(init: {
    status: number;
    code: string;
    message: string;
    field?: string;
    reason?: string;
    retryAfter?: number;
    body?: APIErrorBody;
    cause?: unknown;
  }) {
    super(init.message, init.cause === undefined ? undefined : { cause: init.cause });
    this.status = init.status;
    this.code = init.code;
    if (init.field !== undefined) this.field = init.field;
    if (init.reason !== undefined) this.reason = init.reason;
    if (init.retryAfter !== undefined) this.retryAfter = init.retryAfter;
    if (init.body !== undefined) this.body = init.body;
  }
}

/** Parses Retry-After: delta seconds or an HTTP date. */
export function parseRetryAfter(v: string | null): number | undefined {
  if (v === null || v.trim() === "") return undefined;
  if (/^\d+$/.test(v.trim())) return Number(v.trim());
  const t = Date.parse(v);
  if (Number.isNaN(t)) return undefined;
  return Math.max(0, Math.ceil((t - Date.now()) / 1000));
}

/** Builds a MercuryError from a non-2xx response. */
export async function errorFromResponse(res: Response): Promise<MercuryError> {
  const retryAfter = parseRetryAfter(res.headers.get("Retry-After"));
  let text = "";
  try {
    text = await res.text();
  } catch {
    // body unreadable; fall through with the status line
  }
  let body: APIErrorBody | undefined;
  try {
    const parsed = JSON.parse(text) as { error?: APIErrorBody };
    if (parsed && typeof parsed.error === "object" && parsed.error !== null && typeof parsed.error.code === "string") {
      body = parsed.error;
    }
  } catch {
    // not JSON (a proxy page, for example)
  }
  const init: ConstructorParameters<typeof MercuryError>[0] = {
    status: res.status,
    code: body?.code ?? `http_${res.status}`,
    message: body?.message ?? (text.trim().slice(0, 200) || `HTTP ${res.status} ${res.statusText}`.trim()),
  };
  if (body?.field) init.field = body.field;
  if (body?.reason) init.reason = body.reason;
  if (retryAfter !== undefined) init.retryAfter = retryAfter;
  if (body) init.body = body;
  return new MercuryError(init);
}
