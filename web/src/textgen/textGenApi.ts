// The text generator's calls: the console's (create, list, save, try) and the
// shapes shared with the public page (a run's events, a batch's progress).
import { ApiError, api, apiCall, currentToken, readResponse, refresh, type Assistant, type AssistantConfig } from "../api";
import type { VarSpec } from "../components/VarForm";
import type { KeyOps } from "../pages/Access";
import type { BatchClient } from "./BatchRunner";
import { specsOf } from "./textGenForm";

/** What only a text generator's config has. */
export type TextGenConfig = Omit<AssistantConfig, "agent"> & {
  kind?: "completion";
  profile?: { description?: string; icon?: string };
  completion?: { main_variable?: string };
  agent?: AssistantConfig["agent"];
};
/** An assistant of kind "completion". */
export type TextGenApp = Omit<Assistant, "config"> & { config: TextGenConfig; created_by?: string };

export type TextGenInput = { name: string; description?: string; icon?: string };

/** What a run reports when it ends (the server's message_end event, as far as the form needs it). */
export type CompletionEnd = { message_id: string; status: "done" | "stopped" | "error"; latency_ms: number; usage?: { input_tokens: number; output_tokens: number } };
export type CompletionHandlers = {
  start: (messageId: string) => void;
  delta: (text: string) => void;
  end: (e: CompletionEnd) => void;
  error: (code: string, message: string) => void;
};
export type CompletionBody = { inputs: Record<string, string>; variation_of?: string };
/** A way to run the form: the console's draft, a public page, anything that streams the same events. */
export type CompletionRun = (body: CompletionBody, on: CompletionHandlers, signal: AbortSignal) => Promise<void>;

/** completionEvents maps the server's events (start, message, message_end, error) onto handlers. */
export function completionEvents(on: CompletionHandlers) {
  return (type: string, d: Record<string, unknown>) => {
    if (type === "start") on.start(String(d.message_id));
    else if (type === "message") on.delta(String(d.delta));
    else if (type === "message_end") on.end(d as unknown as CompletionEnd);
    else if (type === "error") on.error(String(d.code), String(d.message));
  };
}

// ---- batches ----

export type BatchStatus = "running" | "done" | "stopped" | "interrupted";
export type RowStatus = "pending" | "running" | "done" | "failed" | "stopped";
export type BatchInfo = {
  id: string;
  status: BatchStatus;
  file_name: string;
  total: number;
  done: number;
  failed: number;
  columns: string[];
  created_at: string;
  finished_at?: string;
};
export type BatchRow = { index: number; inputs: Record<string, string>; status: RowStatus; answer?: string; error?: string; message_id?: string };
export type BatchProgress = BatchInfo & { rows: BatchRow[] };

const o = (orbitId: string) => `/api/v1/orbits/${orbitId}`;

/** streamRun posts a body and reads the Server-Sent Events that answer it (console, signed in). */
async function streamRun(path: string, body: CompletionBody, on: CompletionHandlers, signal: AbortSignal): Promise<void> {
  const send = () =>
    fetch(path, {
      method: "POST",
      headers: { "Content-Type": "application/json", Accept: "text/event-stream", Authorization: `Bearer ${currentToken()}` },
      body: JSON.stringify(body),
      credentials: "same-origin",
      signal,
    });
  let res = await send();
  if (res.status === 401 && (await refresh())) res = await send();
  if (!res.ok || !res.body || !res.headers.get("Content-Type")?.startsWith("text/event-stream")) {
    const data = await res.json().catch(() => null);
    const e = data?.error ?? {};
    throw new ApiError(res.status, e.code ?? "unknown", e.message ?? res.statusText, e.field, e.reason, e);
  }
  const handle = completionEvents(on);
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
      if (data) handle(type, JSON.parse(data));
    }
  }
}

export const textGenApi = {
  list: (orbitId: string) => apiCall<{ data: TextGenApp[] }>("GET", `${o(orbitId)}/text-generators`).then((r) => r.data),
  create: (orbitId: string, b: TextGenInput) => apiCall<TextGenApp>("POST", `${o(orbitId)}/text-generators`, b),
  get: (orbitId: string, id: string) => api.assistant(orbitId, id) as Promise<unknown> as Promise<TextGenApp>,
  update: (orbitId: string, id: string, name: string, config: TextGenConfig) =>
    api.updateAssistant(orbitId, id, name, config as unknown as AssistantConfig) as Promise<unknown> as Promise<TextGenApp>,
  /** run tries the form on the draft; the answer streams. */
  run: (orbitId: string, id: string): CompletionRun => (body, on, signal) => streamRun(`${o(orbitId)}/assistants/${id}/completion`, body, on, signal),
};

/** authedText reads a text answer (a CSV) of the console, with its suggested file name. */
async function authedText(path: string): Promise<{ text: string; name: string }> {
  const send = () => fetch(path, { headers: { Authorization: `Bearer ${currentToken()}` }, credentials: "same-origin" });
  let res = await send();
  if (res.status === 401 && (await refresh())) res = await send();
  if (!res.ok) await readResponse(res);
  const m = /filename="?([^";]+)"?/.exec(res.headers.get("Content-Disposition") ?? "");
  return { text: await res.text(), name: m ? m[1] : "results.csv" };
}

/**
 * The console's batches of a text generator: they run the DRAFT (what the
 * try-it pane runs), belong to the signed-in member, and need an editor role.
 */
export function consoleBatchClient(orbitId: string, id: string): BatchClient {
  const base = `${o(orbitId)}/assistants/${id}/completion`;
  return {
    batches: () => apiCall<{ data: BatchInfo[] }>("GET", `${base}/batches`),
    startBatch: (fileName, csv) => apiCall<BatchProgress>("POST", `${base}/batches`, { file_name: fileName, csv }),
    batch: (batchId) => apiCall<BatchProgress>("GET", `${base}/batches/${batchId}`),
    stopBatch: (batchId) => apiCall<void>("POST", `${base}/batches/${batchId}/stop`, {}),
    resumeBatch: (batchId) => apiCall<BatchProgress>("POST", `${base}/batches/${batchId}/resume`, {}),
    results: (batchId) => authedText(`${base}/batches/${batchId}/results.csv`),
    template: () => authedText(`${base}/template.csv`),
  };
}

/** createTextGenerator makes a blank text generator for the Studio's create menu. */
export function createTextGenerator(orbitId: string, name: string): Promise<TextGenApp> {
  return textGenApi.create(orbitId, { name });
}

/** The console address of a text generator and its sections (the lead wires the route). */
export const textGenPath = (orbitId: string, id?: string, view?: string) =>
  `/o/${orbitId}/text-generators${id ? `/${id}${view ? `/${view}` : ""}` : ""}`;

/** The form's fields of a saved text generator. */
export const formOf = (app: Pick<TextGenApp, "config">): VarSpec[] => specsOf(app.config.prompt, app.config.variables);

/** A ready request for the Service API, for the Access point page. */
export function serviceExample(origin: string, key: string, specs: VarSpec[]): string {
  const inputs = Object.fromEntries(specs.map((s) => [s.name, s.type === "number" ? 1 : (s.default || s.options?.[0] || "…")]));
  return [
    `curl ${origin}/api/v1/service/completion \\`,
    `  -H "Authorization: Bearer ${key}" \\`,
    `  -H "Content-Type: application/json" \\`,
    `  -d '${JSON.stringify({ inputs, user: "client-42", stream: false }).replace(/'/g, "'\\''")}'`,
  ].join("\n");
}

/** The API keys of a text generator, with the completion call as the example. */
export function textGenKeys(orbitId: string, assistant: Assistant): KeyOps {
  const specs = specsOf(assistant.config.prompt, assistant.config.variables);
  return {
    id: assistant.id,
    list: () => api.apiKeys(orbitId, assistant.id),
    create: (name) => api.createAPIKey(orbitId, assistant.id, name),
    remove: (keyId) => api.deleteAPIKey(orbitId, assistant.id, keyId),
    placeholder: "mk-…",
    example: (key) => serviceExample(location.origin, key, specs),
  };
}
