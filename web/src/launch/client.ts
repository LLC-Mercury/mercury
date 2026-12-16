// Launchpad and Insights: the console calls, and the client of public app pages.
import {
  ApiError,
  currentToken,
  readResponse,
  refresh,
  request,
  type ChatBackend,
  type ChatMessage,
  type Conversation,
  type FlowRunResult,
} from "../api";
import type { VarSpec } from "../components/VarForm";
import { completionEvents, type BatchInfo, type BatchProgress, type CompletionBody, type CompletionHandlers } from "../textgen/textGenApi";
import type { PublicBrand } from "../branding/brandModel";

export type Accent = "mercury" | "ocean" | "forest" | "amber" | "rose" | "violet" | "graphite";
export const accents: Accent[] = ["mercury", "ocean", "forest", "amber", "rose", "violet", "graphite"];

/** The widget button's colour for each accent: all of them carry white text. */
export const accentColor: Record<Accent, string> = {
  mercury: "#2b3346",
  ocean: "#0e7490",
  forest: "#2f7d4f",
  amber: "#b45309",
  rose: "#be185d",
  violet: "#7c3aed",
  graphite: "#3f4654",
};

/** One speech model of a connected provider: reading aloud (voice, format) or listening. */
export type AudioModel = { credential_id: string; model: string; voice?: string; format?: "mp3" | "opus" };

export type Site = {
  title: string;
  description: string;
  icon: string;
  accent: Accent;
  starters: string[];
  access: "link" | "members";
  interface: "chat" | "writer";
  feedback: boolean;
  follow_ups: boolean;
  read_aloud: boolean;
  branding: boolean;
  annotations: { enabled: boolean; threshold: number };
  /** Speech models; null is off (the browser's voice reads aloud, no microphone). */
  voice: { tts: AudioModel | null; stt: AudioModel | null };
  widget_position: "right" | "left";
  /** Sites whose widget may talk to the page's chat; empty means any site. */
  embed_origins: string[];
};

export type AppKind = "assistant" | "flow" | "chat_flow";

export type InputField = {
  name: string;
  label: string;
  type: "text" | "paragraph" | "number" | "select" | "checkbox" | "json";
  required: boolean;
  options?: string[];
  max_length?: number;
};

export type PageInfo = {
  kind: AppKind;
  name: string;
  site: Site;
  greeting?: string;
  variables?: string[];
  /** The variables with their declarations: required, type, default, options. */
  variable_specs?: VarSpec[];
  /** "completion" is a text generator: a form and one answer instead of a chat. */
  mode?: "chat" | "completion";
  /** The form field a text generator searches its knowledge with. */
  main_variable?: string;
  /** The most rows a text generator's batch may have. */
  batch_limit?: number;
  inputs?: InputField[];
  /** Which speech models the page has; the models themselves stay private. */
  voice?: { tts: boolean; stt: boolean };
  /** The orbit's brand merged with this app's own settings (the app's colour and icon win). */
  brand?: PublicBrand;
};

export type Annotation = {
  id: string;
  app_id: string;
  question: string;
  answer: string;
  hits: number;
  last_hit_at?: string;
  created_at: string;
  updated_at: string;
};

export type Day = {
  day: string;
  messages: number;
  runs: number;
  users: number;
  errors: number;
  tokens_in: number;
  tokens_out: number;
  cost: number;
  latency_ms: number;
  likes: number;
  dislikes: number;
  annotated: number;
  /** Part of this day comes from the log archive: its records were moved to a file and only their numbers remain. */
  archived?: boolean;
};
export type AppStat = {
  id: string;
  kind: AppKind;
  name: string;
  turns: number;
  users: number;
  cost: number;
  likes: number;
  dislikes: number;
  errors: number;
};
export type Stats = { days: Day[]; totals: Day; apps: AppStat[] };

export type Turn = {
  id: string;
  app_id: string;
  app_name: string;
  kind: AppKind;
  conversation_id?: string;
  source: string;
  user: string;
  query: string;
  inputs?: string;
  answer: string;
  status: string;
  error?: string;
  tokens_in: number;
  tokens_out: number;
  cost?: number;
  latency_ms: number;
  rating?: number;
  comment?: string;
  annotated?: boolean;
  /** Set when a moderation check replaced the answer: at the question or at the answer. */
  moderated?: "input" | "output";
  moderation_note?: string;
  created_at: string;
};
/** The UTC days (YYYY-MM-DD) whose records were moved to the archive. */
export type ArchivedRange = { from: string; through: string };
export type LogQuery = { app?: string; source?: string; rating?: string; status?: string; moderated?: string; q?: string; before?: number; before_id?: string; limit?: number };

export type BlueprintWarning = { what: string; name: string; kind?: string; matched_name?: string; message?: string };
export type ImportResult = { kind: AppKind; id: string; name: string; warnings: BlueprintWarning[] };

const orbit = (id: string) => `/api/v1/orbits/${id}`;
const app = (orbitId: string, appId: string) => `${orbit(orbitId)}/apps/${appId}`;
const qs = (o: Record<string, string | number | undefined>) => {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(o)) if (v !== undefined && v !== "") p.set(k, String(v));
  const s = p.toString();
  return s ? `?${s}` : "";
};

export const launchApi = {
  site: (orbitId: string, appId: string) => request<Site>("GET", `${app(orbitId, appId)}/site`),
  saveSite: (orbitId: string, appId: string, site: Site) => request<Site>("PUT", `${app(orbitId, appId)}/site`, site),
  annotations: (orbitId: string, appId: string, q = "") =>
    request<{ data: Annotation[] }>("GET", `${app(orbitId, appId)}/annotations${qs({ q })}`).then((r) => r.data),
  createAnnotation: (orbitId: string, appId: string, question: string, answer: string) =>
    request<Annotation>("POST", `${app(orbitId, appId)}/annotations`, { question, answer }),
  updateAnnotation: (orbitId: string, appId: string, id: string, question: string, answer: string) =>
    request<void>("PUT", `${app(orbitId, appId)}/annotations/${id}`, { question, answer }),
  deleteAnnotation: (orbitId: string, appId: string, id: string) => request<void>("DELETE", `${app(orbitId, appId)}/annotations/${id}`),
  rate: (orbitId: string, appId: string, targetId: string, rating: number) =>
    request<void>("POST", `${app(orbitId, appId)}/feedback`, { target_id: targetId, rating }),
  stats: (orbitId: string, days: number, appId = "") =>
    request<Stats>("GET", `${orbit(orbitId)}/insights/stats${qs({ days, app: appId, tz: -new Date().getTimezoneOffset() })}`),
  logs: (orbitId: string, q: LogQuery) => request<{ data: Turn[]; archived?: ArchivedRange }>("GET", `${orbit(orbitId)}/insights/logs${qs(q)}`),
  conversation: (orbitId: string, convId: string) =>
    request<{ data: Turn[] }>("GET", `${orbit(orbitId)}/insights/conversations/${convId}`).then((r) => r.data),
  retention: (orbitId: string) => request<{ days: number; choices: number[] }>("GET", `${orbit(orbitId)}/insights/retention`),
  setRetention: (orbitId: string, days: number) =>
    request<{ days: number; choices: number[] }>("PUT", `${orbit(orbitId)}/insights/retention`, { days }),
  setFlowPublic: (orbitId: string, flowId: string, enabled: boolean, newLink = false) =>
    request<{ public?: { enabled: boolean; code?: string } }>("PUT", `${orbit(orbitId)}/flows/${flowId}/public`, {
      enabled,
      new_link: newLink,
    }),
  importBlueprint: (orbitId: string, text: string) => request<ImportResult>("POST", `${orbit(orbitId)}/blueprints`, { blueprint: text }),
  /** download fetches a file the console is allowed to read and saves it. */
  download: async (path: string, fallbackName: string) => {
    const send = () => fetch(path, { headers: { Authorization: `Bearer ${currentToken()}` }, credentials: "same-origin" });
    let res = await send();
    if (res.status === 401 && (await refresh())) res = await send();
    if (!res.ok) await readResponse(res);
    const blob = await res.blob();
    const m = /filename\*?=(?:UTF-8'')?"?([^";]+)"?/.exec(res.headers.get("Content-Disposition") ?? "");
    const a = document.createElement("a");
    a.href = URL.createObjectURL(blob);
    a.download = m ? decodeURIComponent(m[1]) : fallbackName;
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 1000);
  },
  exportLogs: (orbitId: string, days: number, format: "csv" | "jsonl", appId = "") =>
    launchApi.download(`${orbit(orbitId)}/insights/export${qs({ days, format, app: appId })}`, `mercury-logs.${format}`),
  exportBlueprint: (orbitId: string, appId: string) =>
    launchApi.download(`${app(orbitId, appId)}/blueprint`, "app.mercury.yaml"),
};

// ---- the public page ----

const visitorKey = "mercury-visitor";

function visitorHeaders(): Record<string, string> {
  const h: Record<string, string> = {};
  try {
    const id = localStorage.getItem(visitorKey);
    if (id) h["X-Mercury-Visitor"] = id;
  } catch {
    // Storage can be off in a frame; the cookie still works on the page itself.
  }
  const tok = currentToken();
  if (tok) h["Authorization"] = `Bearer ${tok}`;
  return h;
}

function remember(res: Response) {
  const id = res.headers.get("X-Mercury-Visitor");
  if (!id) return;
  try {
    localStorage.setItem(visitorKey, id);
  } catch {
    // ignore
  }
}

async function pageFetch<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers = visitorHeaders();
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const res = await fetch(path, {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
    credentials: "same-origin",
  });
  remember(res);
  return readResponse<T>(res);
}

/** pageText reads a text answer (a CSV) of a public page, with its suggested file name. */
async function pageText(path: string): Promise<{ text: string; name: string }> {
  const res = await fetch(path, { headers: visitorHeaders(), credentials: "same-origin" });
  remember(res);
  if (!res.ok) await readResponse(res);
  const m = /filename="?([^";]+)"?/.exec(res.headers.get("Content-Disposition") ?? "");
  return { text: await res.text(), name: m ? m[1] : "results.csv" };
}

/** pageBlob posts something other than JSON and reads a JSON or audio answer. */
async function pageBlob(path: string, body: BodyInit, contentType: string): Promise<Response> {
  const res = await fetch(path, {
    method: "POST",
    headers: { ...visitorHeaders(), "Content-Type": contentType },
    body,
    credentials: "same-origin",
  });
  remember(res);
  if (!res.ok) await readResponse(res);
  return res;
}

/** pageEvents posts to a public page and reads the answer's Server-Sent Events. */
async function pageEvents(path: string, body: unknown, signal: AbortSignal, onEvent: (type: string, data: Record<string, unknown>) => void) {
  const res = await fetch(path, {
    method: "POST",
    headers: { ...visitorHeaders(), "Content-Type": "application/json", Accept: "text/event-stream" },
    body: JSON.stringify(body),
    credentials: "same-origin",
    signal,
  });
  remember(res);
  if (!res.ok || !res.body || !res.headers.get("Content-Type")?.startsWith("text/event-stream")) {
    await readResponse(res);
    throw new ApiError(res.status, "unknown", res.statusText);
  }
  const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
  let buf = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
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
      if (data) onEvent(type, JSON.parse(data));
    }
  }
}

export type FlowRunHandlers = {
  start: (runId: string, conversationId: string) => void;
  node: (title: string, status: string, id: string) => void;
  delta: (text: string) => void;
  done: (r: FlowRunResult) => void;
  error: (code: string, message: string) => void;
};

export type PageClient = ReturnType<typeof pageClient>;

/** pageClient talks to one public app page. */
export function pageClient(code: string) {
  const base = `/api/v1/public/${encodeURIComponent(code)}`;
  const run = (body: { inputs?: Record<string, unknown>; query?: string; conversation_id?: string }, on: FlowRunHandlers, signal: AbortSignal) =>
    pageEvents(`${base}/run`, body, signal, (type, d) => {
      if (type === "start") on.start(String(d.run_id), String(d.conversation_id ?? ""));
      else if (type === "node") on.node(String(d.title ?? ""), String(d.status), String(d.node_id ?? ""));
      else if (type === "message") on.delta(String(d.delta));
      else if (type === "done") on.done(d as unknown as FlowRunResult);
      else if (type === "error") on.error(String(d.code), String(d.message));
    });

  const chat: ChatBackend = {
    conversations: () => pageFetch<{ data: Conversation[] }>("GET", `${base}/conversations`).then((r) => r.data),
    messages: (convId) => pageFetch<{ data: ChatMessage[] }>("GET", `${base}/conversations/${convId}/messages`).then((r) => r.data),
    send: (body, on, signal) =>
      pageEvents(`${base}/chat`, body, signal, (type, d) => {
        if (type === "start") on.start(String(d.conversation_id), String(d.message_id));
        else if (type === "message") on.delta(String(d.delta));
        else if (type === "step") on.step?.(d as never);
        else if (type === "message_end") on.end(d as never);
        else if (type === "error") on.error(String(d.code), String(d.message));
      }),
  };

  // A chat flow speaks through runs: each run is one question and answer.
  const flowChat: ChatBackend = {
    conversations: chat.conversations,
    messages: (convId) =>
      pageFetch<{ data: { id: string; query: string; answer: string; status: string; error?: string; latency_ms: number; rating?: number; created_at: string }[] }>(
        "GET",
        `${base}/conversations/${convId}/messages`,
      ).then((r) =>
        r.data.map((x) => ({
          id: x.id,
          query: x.query,
          answer: x.answer,
          status: x.status === "succeeded" ? "done" : x.status === "stopped" ? "stopped" : "error",
          error: x.error,
          model: "",
          tokens_in: 0,
          tokens_out: 0,
          latency_ms: x.latency_ms,
          rating: x.rating,
          created_at: x.created_at,
        })),
      ),
    send: (body, on, signal) => {
      let conv = body.conversation_id ?? "";
      return run(
        { query: body.query, conversation_id: body.conversation_id, inputs: body.inputs },
        {
          start: (runId, convId) => {
            conv = convId;
            on.start(convId, runId);
          },
          node: () => undefined,
          delta: on.delta,
          done: (r) =>
            r.status === "succeeded" || r.status === "stopped"
              ? on.end({
                  conversation_id: conv,
                  message_id: r.run_id,
                  status: r.status === "succeeded" ? "done" : "stopped",
                  usage: { input_tokens: 0, output_tokens: 0 },
                  cost: null,
                  latency_ms: r.elapsed_ms,
                })
              : on.error(r.error_code || "node_failed", r.error || ""),
          error: on.error,
        },
        signal,
      );
    },
  };

  // A text generator: one run per request, and batches of rows from a CSV.
  const completion = {
    run: (body: CompletionBody, on: CompletionHandlers, signal: AbortSignal) => pageEvents(`${base}/completion`, body, signal, completionEvents(on)),
    batches: () => pageFetch<{ data: BatchInfo[]; limits: { rows: number; csv_kb: number } }>("GET", `${base}/completion/batches`),
    startBatch: (fileName: string, csv: string) => pageFetch<BatchProgress>("POST", `${base}/completion/batches`, { file_name: fileName, csv }),
    batch: (id: string) => pageFetch<BatchProgress>("GET", `${base}/completion/batches/${id}`),
    stopBatch: (id: string) => pageFetch<void>("POST", `${base}/completion/batches/${id}/stop`, {}),
    resumeBatch: (id: string) => pageFetch<BatchProgress>("POST", `${base}/completion/batches/${id}/resume`, {}),
    results: (id: string) => pageText(`${base}/completion/batches/${id}/results.csv`),
  };

  return {
    info: () => pageFetch<PageInfo>("GET", base),
    completion,
    chat,
    flowChat,
    run,
    stop: (runId: string) => pageFetch<void>("POST", `${base}/runs/${runId}/stop`, {}),
    rate: (targetId: string, rating: number, comment = "") => pageFetch<void>("POST", `${base}/feedback`, { target_id: targetId, rating, comment }),
    /** speak reads a text aloud with the page's speech model. */
    speak: (text: string) =>
      pageBlob(`${base}/tts`, JSON.stringify({ text }), "application/json").then((r) => r.blob()),
    /** transcribe turns a recording (webm, ogg, mp4) into text. */
    transcribe: (audio: Blob, lang: string) =>
      pageBlob(`${base}/stt?lang=${encodeURIComponent(lang)}`, audio, audio.type || "audio/webm")
        .then((r) => r.json() as Promise<{ text: string }>)
        .then((r) => r.text),
    followUps: (messageId: string) => pageFetch<{ data: string[] }>("POST", `${base}/messages/${messageId}/follow-ups`, {}).then((r) => r.data),
  };
}

// ---- the page a «Ждать человека» step's link opens ----

export type WaitPage = {
  flow_name: string;
  title: string;
  message: string;
  fields: InputField[];
  submit_label: string;
  status: "waiting" | "answered" | "expired" | "cancelled";
  expires_at: string;
  brand?: PublicBrand;
};

/** waitClient reads and answers one human step's form; no sign-in needed. */
export function waitClient(token: string) {
  const base = `/api/v1/public/waits/${encodeURIComponent(token)}`;
  return {
    info: () => pageFetch<WaitPage>("GET", base),
    answer: (values: Record<string, unknown>) => pageFetch<{ status: string }>("POST", base, { values }),
  };
}
