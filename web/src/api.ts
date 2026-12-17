// Mercury API client.
// The access token lives only in memory. The refresh token is an HttpOnly cookie;
// refresh and logout echo the readable CSRF cookie in X-CSRF-Token.

export type Account = { id: string; email: string; name: string; locale: "ru" | "en"; created_at: string; operator?: boolean };
export type Orbit = { id: string; name: string; plan: string; role: Role; created_at: string };
export type Member = {
  account_id: string;
  email: string;
  name: string;
  role: Role;
  joined_at: string;
  /** A custom role narrows what the base role allows; null for a plain role. */
  custom_role: { id: string; name: string } | null;
  custom_role_id?: string;
};
/** One signed-in browser or device. */
export type SessionInfo = { id: string; created_at: string; last_used_at: string; user_agent?: string; ip?: string; current: boolean };
export type Area = "assistants" | "flows" | "libraries" | "tools" | "launch" | "spend" | "members" | "settings";
export type AccessLevel = "none" | "view" | "edit";
export type ScopedArea = "assistants" | "flows" | "libraries";
export type CustomRole = {
  id: string;
  name: string;
  base_role: "admin" | "editor" | "viewer";
  access: Record<Area, AccessLevel>;
  /** Item allow-lists; an area without an entry shows everything. */
  only?: Partial<Record<ScopedArea, string[]>>;
  members: number;
};
export type RoleInput = Pick<CustomRole, "name" | "base_role" | "access"> & { only: Partial<Record<ScopedArea, string[]>> };
/** What the signed-in member may use; access is null for a plain role. */
export type Permissions = {
  role: Role;
  custom_role: { id: string; name: string } | null;
  access: Record<Area, AccessLevel> | null;
  only: Partial<Record<ScopedArea, string[]>>;
};
export type Role = "owner" | "admin" | "editor" | "viewer";
export type Invite = { id: string; orbit_id: string; email: string; role: Role; invited_by: string; expires_at: string; created_at: string };
/** The answer to creating or resending an invite: the link is always there; emailed says whether it was mailed. */
export type InviteResult = { invite: Invite; url: string; emailed: boolean; email_error?: string };
export type InvitePreview = { orbit_name: string; inviter_name: string; email: string; role: Role; expires_at: string };

export type ProviderKind = "gemini" | "yandex" | "gigachat" | "anymodel" | "apilsin" | "openai" | "anthropic" | "openai_compatible";
export type ProviderOption = { key: string; required: boolean; choices?: string[]; default?: string };
export type ProviderInfo = {
  kind: ProviderKind;
  name: string;
  default_base_url?: string;
  needs_base_url: boolean;
  key_optional: boolean;
  keys_url?: string;
  options?: ProviderOption[];
  capabilities: string[];
  embedding_models?: string[];
  /** The provider has a /rerank endpoint; rerank_models suggests models for it. */
  rerank?: boolean;
  rerank_models?: string[];
};
export type Provider = {
  id: string;
  kind: ProviderKind;
  name: string;
  base_url?: string;
  key_hint?: string;
  options?: Record<string, string>;
  local: boolean;
  created_at: string;
};
export type OrbitSettings = { local_only: boolean; default_credential_id: string; default_model: string };
export type CompareBody = {
  credential_id: string;
  model: string;
  query: string;
  inputs?: Record<string, string>;
  history: { role: "user" | "assistant"; content: string }[];
};
export type Model = { id: string; name?: string };
export type ModelParams = { temperature?: number; top_p?: number; max_tokens?: number };
export type AssistantConfig = {
  prompt: string;
  greeting: string;
  credential_id: string;
  model: string;
  params: ModelParams;
  history_tokens: number;
  fallback_credential_id?: string;
  fallback_model?: string;
  knowledge?: Knowledge;
  agent?: AgentConfig;
  /** Declarations of the prompt's {{variables}}; one with no declaration is optional text. */
  variables?: import("./components/VarForm").VarSpec[];
};
export type Knowledge = {
  libraries: string[];
  top_k?: number;
  min_score?: number;
  strict?: boolean;
  as_tool?: boolean;
  filter?: MetadataFilter;
};
export type FilterOp = "eq" | "ne" | "in" | "not_in" | "contains" | "gt" | "gte" | "lt" | "lte" | "exists" | "not_exists";
export type MetaValue = string | number | boolean;
export type FilterCond = { key: string; op: FilterOp; value?: MetaValue | MetaValue[] };
/** Keeps documents whose metadata passes all conditions, or any of them. */
export type MetadataFilter = { all?: FilterCond[]; any?: FilterCond[] };
export type MetadataKey = {
  key: string;
  type: "string" | "number" | "boolean" | "mixed";
  count: number;
  examples: MetaValue[];
  builtin?: boolean;
  reserved?: boolean;
};
export type ToolRef = { connector: string; tools?: string[] };
export type AgentConfig = { tools: ToolRef[]; max_steps?: number };
export type ConnectorKind = "builtin" | "openapi" | "mcp" | "mcp-stdio" | "web_search" | "flow" | "plugin";
export type AuthKind = "none" | "bearer" | "header" | "query" | "basic" | "oauth";
export type ConnectorTool = {
  name: string;
  title?: string;
  description: string;
  schema: Record<string, unknown>;
  read_only?: boolean;
  off?: boolean;
  method?: string;
  path?: string;
};
export type ConnectorConfig = {
  url?: string;
  spec_url?: string;
  auth: AuthKind;
  auth_name?: string;
  username?: string;
  search?: "tavily" | "brave";
  /** The published flow a flow connector runs. */
  flow_id?: string;
  /** OAuth: a client registered by hand (empty: Mercury registers itself). */
  oauth_client_id?: string;
  oauth_scope?: string;
  /** mcp-stdio: a command the instance allows, its arguments, and the names of its secret variables. */
  command?: string;
  args?: string[];
  env_names?: string[];
  /** plugin: sha256 and size of the .wasm file, and the settings that have a value. */
  plugin_sha?: string;
  plugin_size?: number;
  config_keys?: string[];
};
export type PluginManifest = {
  name: string;
  version?: string;
  description?: string;
  tools: { name: string; description: string; input_schema?: Record<string, unknown>; read_only?: boolean }[];
  permissions: {
    hosts?: string[];
    config?: { key: string; label?: string; secret?: boolean; required?: boolean }[];
    max_memory_pages?: number;
    timeout_ms?: number;
  };
};
export type PluginUpload = { sha256: string; size: number; manifest: PluginManifest };
export type OAuthStatus = { connected: boolean; needs_sign_in: boolean; issuer?: string };
export type StdioInfo = { enabled: boolean; commands: string[] };
export type Connector = {
  id: string;
  kind: ConnectorKind;
  name: string;
  description: string;
  config: ConnectorConfig;
  has_secret: boolean;
  secret_hint?: string;
  tools: ConnectorTool[];
  /** plugin: what the plugin offers and asks for. */
  plugin?: PluginManifest;
  oauth?: OAuthStatus;
  error?: string;
  /** A plugin uploaded for debugging: works in the console only. */
  debug?: boolean;
  checked_at: string;
  created_at: string;
  updated_at: string;
};
export type ConnectorInput = {
  kind?: ConnectorKind;
  name: string;
  description?: string;
  config: ConnectorConfig;
  spec?: string;
  /** Leave out to keep the stored secret; "" removes it. */
  secret?: string;
  /** mcp-stdio and plugin: environment variables or settings (secrets); leave out to keep the stored ones. */
  env?: Record<string, string>;
  off?: string[];
};
export type ToolOutput = { text: string; is_error?: boolean; logs?: string };
/** One thing an agent did before its answer. */
export type Step = {
  id: string;
  kind: "thought" | "tool";
  text?: string;
  tool?: string;
  title?: string;
  source?: string;
  args?: unknown;
  output?: string;
  status?: "running" | "done" | "error";
  ms?: number;
};
export type Citation = {
  n: number;
  document_id: string;
  document_name: string;
  library_id: string;
  page?: number;
  score: number;
  content: string;
};
export type ChunkSettings = {
  max_tokens: number;
  overlap: number;
  separator: string;
  remove_links: boolean;
  /** How the base is built; parent and qa are set in their modes (see LibraryStructure). */
  mode?: StructureMode;
  parent?: ParentSettings;
  qa?: QASettings;
};
export type StructureMode = "plain" | "parent_child" | "qa";
export type ParentSettings = { by: "paragraph" | "whole"; max_tokens: number; separator: string };
export type QASettings = { credential_id: string; model: string; language: "auto" | "ru" | "en"; per_chunk: number };
export type SearchMode = "hybrid" | "vector" | "keyword";
export type RerankMode = "off" | "model" | "llm";
export type RerankSettings = { mode: RerankMode; credential_id?: string; model?: string; candidates?: number; min_score?: number };
export type SearchSettings = { mode: SearchMode; weight: number; top_k: number; min_score: number; rerank?: RerankSettings };
export type Library = {
  id: string;
  name: string;
  description: string;
  credential_id: string;
  embedding_model: string;
  /** Provider and model that embed while the primary one is down; the server also needs `compatible`. */
  embedding_fallback?: { credential_id: string; model: string; compatible: boolean } | null;
  /** The vision model that reads scans and pictures; null or missing when recognition is off. */
  ocr?: { credential_id: string; model: string } | null;
  dims: number;
  chunks: ChunkSettings;
  search: SearchSettings;
  documents: number;
  passages: number;
  size: number;
  pending: number;
  created_at: string;
  updated_at: string;
  /** Missing means internal: documents Mercury indexes itself. */
  kind?: LibraryKind;
  /** The external knowledge API an external base is bound to. */
  external?: ExternalBinding;
};
export type LibraryKind = "internal" | "external";
export type ExternalBinding = { api_id: string; knowledge_id: string; top_k: number; score_threshold: number };
export type LibraryInput = {
  name: string;
  description?: string;
  credential_id: string;
  embedding_model: string;
  embedding_fallback?: { credential_id: string; model: string; compatible: boolean };
  /** Omitted keeps the setting; an empty credential_id and model turn recognition off. */
  ocr?: { credential_id: string; model: string };
  chunks?: ChunkSettings;
  search?: SearchSettings;
  kind?: LibraryKind;
  external?: ExternalBinding;
};
export type DocStatus = "queued" | "parsing" | "chunking" | "generating" | "recognizing" | "embedding" | "ready" | "paused" | "error";
export type LibraryDocument = {
  id: string;
  library_id: string;
  name: string;
  size: number;
  status: DocStatus;
  error?: string;
  enabled: boolean;
  pages: number;
  empty_pages: number;
  chars: number;
  passages: number;
  tokens: number;
  done: number;
  /** The pipeline version the document was last processed with (0: the default pipeline). */
  pipeline_version?: number;
  metadata?: Record<string, MetaValue>;
  created_at: string;
  updated_at: string;
};
export type Passage = {
  id: number;
  position: number;
  page: number;
  content: string;
  tokens: number;
  enabled: boolean;
  edited: boolean;
  hits: number;
  parent_id?: number;
};
export type Chunk = { page: number; content: string; tokens: number; children?: Chunk[] };
export type SearchHit = {
  passage_id: number;
  document_id: string;
  document_name: string;
  library_id: string;
  page: number;
  position: number;
  content: string;
  score: number;
  meaning: number;
  words: number;
  /** Set when content is a parent's text: the child passage that matched. */
  match?: string;
  parent_id?: number;
  /** Set after reranking: score is then the rerank score. */
  rerank?: number;
  first_score?: number;
  first_rank?: number;
  /** What the pipeline (or an external API) attached to the passage. */
  metadata?: Record<string, unknown>;
  /** The hit came from an external knowledge API. */
  external?: boolean;
};
export type SearchResult = {
  hits: SearchHit[];
  took_ms: number;
  tokens: number;
  partial?: boolean;
  rerank_error?: string;
  /** Bases that could not be searched; the hits are those of the others. */
  errors?: { library_id: string; code: string; message: string }[];
};
export type SearchQuery = {
  query: string;
  mode?: SearchMode;
  top_k?: number;
  min_score?: number;
  weight?: number;
  filter?: MetadataFilter;
  rerank?: boolean;
};
export type Assistant = {
  id: string;
  orbit_id: string;
  name: string;
  config: AssistantConfig;
  variables: string[];
  /** `variables` with their declarations, in the same order. */
  variable_specs?: import("./components/VarForm").VarSpec[];
  created_at: string;
  updated_at: string;
  live?: { id: string; number: number; published_at: string };
  changed: boolean;
  public: { enabled: boolean; code?: string };
  /** The account that made it; absent for apps from before the server kept it. */
  created_by?: string;
  /** Ids of the orbit's tags the app carries. */
  tag_ids?: string[];
};
export type Version ={ id: string; number: number; name: string; notes: string; published_by: string; published_at: string; live: boolean };
export type APIKey = { id: string; name: string; prefix: string; created_at: string; last_used_at?: string };
export type Conversation = { id: string; title: string; inputs: Record<string, string>; created_at: string; updated_at: string };
export type ChatMessage = {
  id: string;
  query: string;
  answer: string;
  status: "done" | "stopped" | "error" | "streaming";
  error?: string;
  model: string;
  tokens_in: number;
  tokens_out: number;
  latency_ms: number;
  cost?: number | null;
  fallback?: boolean;
  citations?: Citation[];
  steps?: Step[];
  annotated?: boolean;
  rating?: number;
  created_at: string;
};
export type ChatEnd = {
  conversation_id: string;
  message_id: string;
  status: "done" | "stopped" | "error";
  usage: { input_tokens: number; output_tokens: number };
  cost: number | null;
  latency_ms: number;
  model?: string;
  fallback?: boolean;
  citations?: Citation[];
  steps?: Step[];
  annotated?: boolean;
};
export type UsageLine = { messages: number; unpriced: number; tokens_in: number; tokens_out: number; cost: number };
export type Usage = {
  month: string;
  limit: number | null;
  currency: "USD";
  total: UsageLine;
  by_assistant: { assistant_id: string; name: string; total: UsageLine; by_source: Record<string, UsageLine> }[];
};
export type ModelPrice = {
  credential_id: string;
  provider: string;
  model: string;
  input: number | null;
  output: number | null;
  source: "" | "provider" | "manual";
};

export type FlowKind = "flow" | "chat";
export type FlowPoint = { x: number; y: number };
export type FlowNode = {
  id: string;
  type: string;
  title: string;
  parent?: string;
  position: FlowPoint;
  size?: { w: number; h: number };
  data: Record<string, unknown>;
  on_error?: { strategy: "fail" | "default" | "branch"; default_outputs?: Record<string, unknown> };
  retry?: { max: number; interval_ms: number };
};
export type FlowEdge = { id: string; source: string; source_handle?: string; target: string };
export type FlowNote = { id: string; text: string; color?: string; position: FlowPoint; size: { w: number; h: number } };
/** The draft's environment variables ride along with the graph on reads (secrets masked). Saving the graph never changes them: use saveFlowEnv. */
export type FlowGraph = { nodes: FlowNode[]; edges: FlowEdge[]; notes: FlowNote[]; env?: FlowEnvVar[] };
export type FlowEnvVar = { id?: string; name: string; type: "string" | "number" | "secret"; value: string; has_value?: boolean };
export type FlowIssue = { severity: "error" | "warning"; code: string; node?: string; field?: string; ref?: string; message: string };
export type FlowVersion = { id: string; number: number; notes?: string; published_at: string; published_by?: string };
export type FlowVersionDetail = FlowVersion & { graph: FlowGraph };
export type FlowStepResult = {
  node_id: string;
  node_type: string;
  title: string;
  status: "succeeded" | "failed" | "stopped";
  inputs?: Record<string, unknown>;
  outputs?: Record<string, unknown>;
  logs?: string;
  handle?: string;
  error?: string;
  error_code?: string;
  tokens_in?: number;
  tokens_out?: number;
  cost?: number | null;
  elapsed_ms: number;
};
export type Flow = {
  id: string;
  orbit_id: string;
  kind: FlowKind;
  name: string;
  description: string;
  revision: number;
  graph?: FlowGraph;
  issues?: FlowIssue[];
  nodes: number;
  live?: FlowVersion;
  changed: boolean;
  public?: { enabled: boolean; code?: string };
  created_at: string;
  updated_at: string;
  updated_by: string;
  /** The account that made the flow; empty for a flow whose maker is unknown. */
  created_by?: string;
  /** Ids of the orbit's tags the flow carries. */
  tag_ids?: string[];
};
export type NodeRun = {
  id: string;
  node_id: string;
  node_type: string;
  title: string;
  parent?: string;
  iteration?: number;
  status: "running" | "succeeded" | "failed" | "skipped" | "stopped" | "retrying" | "waiting";
  attempt: number;
  inputs?: Record<string, unknown>;
  outputs?: Record<string, unknown>;
  logs?: string;
  error?: string;
  handle?: string;
  tokens_in?: number;
  tokens_out?: number;
  started_at: string;
  ms: number;
  seq: number;
  /** Set when the outputs above are a preview: the whole JSON, this many bytes, is at outputs_url. */
  outputs_size?: number;
  outputs_url?: string;
};
export type RunStatus = "running" | "succeeded" | "failed" | "stopped" | "paused" | "interrupted" | "waiting";
/** A «Ждать человека» step's open form, as a run's result lists it. */
export type FlowWait = { id: string; node_id: string; title: string; link: string; expires_at: string };
export type WaitField = {
  name: string;
  label: string;
  type: "text" | "paragraph" | "number" | "select" | "checkbox" | "json";
  required: boolean;
  options?: string[];
  max_length?: number;
};
/** A wait as the console lists it. */
export type WaitRecord = {
  id: string;
  run_id: string;
  node_id: string;
  title: string;
  message: string;
  fields: WaitField[];
  status: "waiting" | "answered" | "expired" | "cancelled";
  created_at: string;
  expires_at: string;
  answered_at?: string;
  responded_by?: string;
  values?: Record<string, unknown>;
  notify_error?: string;
};
/** Which notification channels the orbit has set up. */
export type OrbitChannels = { email: { configured: boolean; from?: string }; telegram: { configured: boolean; bot?: string } };
export type FlowRunResult = {
  run_id: string;
  conversation_id?: string;
  status: RunStatus;
  outputs: Record<string, unknown>;
  answer?: string;
  error?: string;
  error_code?: string;
  error_node?: string;
  usage: { input_tokens: number; output_tokens: number };
  cost?: number | null;
  steps: number;
  elapsed_ms: number;
  waits?: FlowWait[];
};
export type FlowRunSummary = {
  id: string;
  status: RunStatus;
  source: string;
  version?: number;
  conversation_id?: string;
  query?: string;
  error?: string;
  error_node?: string;
  tokens_in: number;
  tokens_out: number;
  cost?: number | null;
  steps: number;
  elapsed_ms: number;
  created_at: string;
};
export type FlowRunDetail = FlowRunSummary & {
  inputs: Record<string, unknown>;
  outputs: Record<string, unknown>;
  answer?: string;
  nodes: NodeRun[];
  waits?: FlowWait[];
};
export type FlowConversation = { id: string; title: string; created_at: string; updated_at: string };
export type FlowRunHandlers = {
  start: (runId: string, conversationId: string) => void;
  node: (n: NodeRun) => void;
  delta: (text: string) => void;
  done: (r: FlowRunResult) => void;
  error: (code: string, message: string) => void;
};

type Session = { access_token: string; access_expires_at: string; account: Account };

export class ApiError extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
    public field?: string,
    public reason?: string,
    /** The whole error object, for codes that carry more (a flow's issues, the latest revision). */
    public extra?: Record<string, unknown>,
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
    throw new ApiError(res.status, e.code ?? "unknown", e.message ?? res.statusText, e.field, e.reason, e);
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
    let res = await raw("POST", "/api/v1/auth/refresh", {}, { "X-CSRF-Token": csrfToken() });
    // A 429 means "slow down", not "signed out": wait and try again before giving up.
    for (let wait = 1000; res.status === 429 && wait <= 4000; wait *= 2) {
      await new Promise((resolve) => setTimeout(resolve, wait));
      res = await raw("POST", "/api/v1/auth/refresh", {}, { "X-CSRF-Token": csrfToken() });
    }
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

/** request calls the console API with the signed-in account (other modules use it). */
export const request = <T,>(method: string, path: string, body?: unknown) => call<T>(method, path, body);

/** readResponse turns a fetch response into its JSON body or an ApiError. */
export const readResponse = <T,>(res: Response) => parse<T>(res);

/** currentToken is the access token, if someone is signed in. */
export const currentToken = () => accessToken;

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

// upload sends one file as multipart/form-data, reporting progress (0..1).
function upload<T>(path: string, file: File, onProgress: (p: number) => void, signal?: AbortSignal): Promise<T> {
  const send = () =>
    new Promise<{ status: number; body: unknown }>((resolve, reject) => {
      const xhr = new XMLHttpRequest();
      xhr.open("POST", path);
      if (accessToken) xhr.setRequestHeader("Authorization", `Bearer ${accessToken}`);
      xhr.upload.onprogress = (e) => e.lengthComputable && onProgress(e.loaded / e.total);
      xhr.onload = () => {
        let body: unknown = null;
        try {
          body = JSON.parse(xhr.responseText);
        } catch {
          body = null;
        }
        resolve({ status: xhr.status, body });
      };
      xhr.onerror = () => reject(new ApiError(0, "network", "network error"));
      xhr.onabort = () => reject(new DOMException("aborted", "AbortError"));
      signal?.addEventListener("abort", () => xhr.abort());
      const form = new FormData();
      form.append("file", file, file.name);
      xhr.send(form);
    });
  return send().then(async (r) => {
    if (r.status === 401 && accessToken !== null && (await refresh())) r = await send();
    if (r.status < 200 || r.status >= 300) {
      const e = (r.body as { error?: { code?: string; message?: string; field?: string; reason?: string } } | null)?.error ?? {};
      throw new ApiError(r.status, e.code ?? "unknown", e.message ?? "upload failed", e.field, e.reason);
    }
    return r.body as T;
  });
}

const lib = (orbitId: string, id: string) => `/api/v1/orbits/${orbitId}/libraries/${id}`;
const libDoc = (orbitId: string, id: string, docId: string) => `${lib(orbitId, id)}/documents/${docId}`;

const conn = (orbitId: string, id?: string) => `/api/v1/orbits/${orbitId}/connectors${id ? `/${id}` : ""}`;

export const api = {
  connectors: (orbitId: string) => call<{ data: Connector[] }>("GET", conn(orbitId)).then((r) => r.data),
  createConnector: (orbitId: string, b: ConnectorInput) => call<Connector>("POST", conn(orbitId), b),
  /** The tool a flow would give, without connecting it. */
  previewConnector: (orbitId: string, b: ConnectorInput) => call<Connector>("POST", `${conn(orbitId)}/preview`, b),
  updateConnector: (orbitId: string, id: string, b: ConnectorInput) => call<Connector>("PATCH", conn(orbitId, id), b),
  refreshConnector: (orbitId: string, id: string) => call<Connector>("POST", `${conn(orbitId, id)}/refresh`, {}),
  deleteConnector: (orbitId: string, id: string) => call<void>("DELETE", conn(orbitId, id)),
  /** Starts the sign-in of an MCP server; send the browser to the returned address. */
  oauthStart: (orbitId: string, id: string) => call<{ url: string }>("POST", `${conn(orbitId, id)}/oauth/start`, {}),
  /** Stores a plugin's .wasm file; the answer has its hash and manifest. */
  uploadPlugin: (orbitId: string, file: File) => upload<PluginUpload>(`${conn(orbitId)}/plugin-upload`, file, () => {}),
  stdioInfo: (orbitId: string) => call<StdioInfo>("GET", `${conn(orbitId)}/stdio-commands`),
  tryTool: (orbitId: string, id: string, tool: string, args: unknown) =>
    call<ToolOutput>("POST", `${conn(orbitId, id)}/tools/${encodeURIComponent(tool)}/try`, { arguments: args }),
  libraries: (orbitId: string) => call<{ data: Library[] }>("GET", `/api/v1/orbits/${orbitId}/libraries`).then((r) => r.data),
  createLibrary: (orbitId: string, b: LibraryInput) => call<Library>("POST", `/api/v1/orbits/${orbitId}/libraries`, b),
  library: (orbitId: string, id: string) => call<Library>("GET", lib(orbitId, id)),
  updateLibrary: (orbitId: string, id: string, b: LibraryInput) => call<Library>("PUT", lib(orbitId, id), b),
  deleteLibrary: (orbitId: string, id: string) => call<void>("DELETE", lib(orbitId, id)),
  documents: (orbitId: string, id: string) =>
    call<{ data: LibraryDocument[] }>("GET", `${lib(orbitId, id)}/documents`).then((r) => r.data),
  uploadDocument: (orbitId: string, id: string, file: File, onProgress: (p: number) => void, signal?: AbortSignal) =>
    upload<LibraryDocument>(`${lib(orbitId, id)}/documents`, file, onProgress, signal),
  documentAction: (orbitId: string, id: string, docId: string, action: "pause" | "resume" | "reindex" | "enable" | "disable") =>
    call<LibraryDocument>("POST", `${libDoc(orbitId, id, docId)}/actions/${action}`, {}),
  deleteDocument: (orbitId: string, id: string, docId: string) => call<void>("DELETE", libDoc(orbitId, id, docId)),
  previewChunks: (orbitId: string, id: string, docId: string, s: ChunkSettings) =>
    call<{ data: Chunk[]; total: number }>("POST", `${libDoc(orbitId, id, docId)}/preview`, s),
  passages: (orbitId: string, id: string, docId: string, offset: number, limit = 30) =>
    call<{ data: Passage[]; total: number }>("GET", `${libDoc(orbitId, id, docId)}/passages?offset=${offset}&limit=${limit}`),
  updatePassage: (orbitId: string, id: string, docId: string, pid: number, b: { content?: string; enabled?: boolean }) =>
    call<Passage>("PATCH", `${libDoc(orbitId, id, docId)}/passages/${pid}`, b),
  search: (orbitId: string, id: string, q: SearchQuery) => call<SearchResult>("POST", `${lib(orbitId, id)}/search`, q),
  updateDocument: (orbitId: string, id: string, docId: string, b: { metadata: Record<string, MetaValue> }) =>
    call<LibraryDocument>("PATCH", libDoc(orbitId, id, docId), b),
  metadataKeys: (orbitId: string, id: string) =>
    call<{ data: MetadataKey[] }>("GET", `${lib(orbitId, id)}/metadata-keys`).then((r) => r.data),
  meta: () =>
    call<{
      name: string;
      version: string;
      allow_signup: boolean;
      max_upload_mb?: number;
      /** Single sign-on, when the server has it: the button label and where it leads. */
      sso?: { name: string; url: string };
      password_login?: boolean;
      /** A Python sidecar is configured: the flow step "Python" is offered. */
      python?: boolean;
      /** The server can email a password reset link (SMTP is set up and password sign-in is on). */
      password_reset?: boolean;
      /** The server can send email: invitations are mailed, and a pending one can be sent again. */
      email?: boolean;
    }>("GET", "/api/v1/meta"),
  /** Asks for a reset link by email. The server answers the same whether or not the account exists. */
  forgotPassword: (email: string) => call<{ status: string }>("POST", "/api/v1/auth/password/forgot", { email }),
  /** Resolves when the link can still be used; rejects with reset_invalid when it cannot. */
  checkReset: (token: string) => call<void>("POST", "/api/v1/auth/password/reset/check", { token }),
  resetPassword: (token: string, password: string) => call<void>("POST", "/api/v1/auth/password/reset", { token, password }),
  register: (b: { email: string; password: string; name: string; locale: string }) => startSession("/api/v1/auth/register", b),
  login: (b: { email: string; password: string }) => startSession("/api/v1/auth/login", b),
  logout: async () => {
    await raw("POST", "/api/v1/auth/logout", {}, { "X-CSRF-Token": csrfToken() }).catch(() => undefined);
    accessToken = null;
  },
  orbits: () => call<{ data: Orbit[] }>("GET", "/api/v1/orbits").then((r) => r.data),
  createOrbit: (name: string) => call<Orbit>("POST", "/api/v1/orbits", { name }),
  renameOrbit: (orbitId: string, name: string) => call<Orbit>("PATCH", `/api/v1/orbits/${orbitId}`, { name }),
  /** confirm is the orbit's name, typed by the owner. */
  deleteOrbit: (orbitId: string, confirm: string) => call<void>("DELETE", `/api/v1/orbits/${orbitId}`, { confirm }),
  transferOwner: (orbitId: string, accountId: string) => call<void>("POST", `/api/v1/orbits/${orbitId}/owner`, { account_id: accountId }),
  hasPassword: () => call<{ has_password: boolean }>("GET", "/api/v1/me").then((r) => r.has_password),
  changePassword: (current: string, next: string) =>
    call<void>("POST", "/api/v1/me/password", { current_password: current, new_password: next }),
  sessions: () => call<{ data: SessionInfo[] }>("GET", "/api/v1/me/sessions").then((r) => r.data),
  revokeSession: (id: string) => call<void>("DELETE", `/api/v1/me/sessions/${encodeURIComponent(id)}`),
  revokeOtherSessions: () => call<{ revoked: number }>("DELETE", "/api/v1/me/sessions").then((r) => r.revoked),
  members: (orbitId: string) => call<{ data: Member[] }>("GET", `/api/v1/orbits/${orbitId}/members`).then((r) => r.data),
  changeRole: (orbitId: string, accountId: string, role: Role) =>
    call<void>("PATCH", `/api/v1/orbits/${orbitId}/members/${accountId}`, { role }),
  roles: (orbitId: string) =>
    call<{ data: CustomRole[]; areas: Area[] }>("GET", `/api/v1/orbits/${orbitId}/roles`).then((r) => r.data),
  createRole: (orbitId: string, r: RoleInput) => call<CustomRole>("POST", `/api/v1/orbits/${orbitId}/roles`, r),
  updateRole: (orbitId: string, id: string, r: RoleInput) => call<CustomRole>("PUT", `/api/v1/orbits/${orbitId}/roles/${id}`, r),
  deleteRole: (orbitId: string, id: string) => call<void>("DELETE", `/api/v1/orbits/${orbitId}/roles/${id}`),
  assignRole: (orbitId: string, accountId: string, roleId: string) =>
    call<void>("PUT", `/api/v1/orbits/${orbitId}/members/${accountId}/role`, { role_id: roleId }),
  permissions: (orbitId: string) => call<Permissions>("GET", `/api/v1/orbits/${orbitId}/permissions`),
  removeMember: (orbitId: string, accountId: string) => call<void>("DELETE", `/api/v1/orbits/${orbitId}/members/${accountId}`),
  invites: (orbitId: string) => call<{ data: Invite[] }>("GET", `/api/v1/orbits/${orbitId}/invites`).then((r) => r.data),
  createInvite: (orbitId: string, email: string, role: Role) =>
    call<InviteResult>("POST", `/api/v1/orbits/${orbitId}/invites`, { email, role }),
  /** Sends a pending invite again by email, with a new link (the old one stops working). */
  resendInvite: (orbitId: string, inviteId: string) => call<InviteResult>("POST", `/api/v1/orbits/${orbitId}/invites/${inviteId}/resend`),
  revokeInvite: (orbitId: string, inviteId: string) => call<void>("DELETE", `/api/v1/orbits/${orbitId}/invites/${inviteId}`),
  previewInvite: (token: string) => call<InvitePreview>("GET", `/api/v1/invites/${encodeURIComponent(token)}`),
  acceptInvite: (token: string) => call<Orbit>("POST", `/api/v1/invites/${encodeURIComponent(token)}/accept`),

  providerCatalog: () => call<{ data: ProviderInfo[] }>("GET", "/api/v1/providers/catalog").then((r) => r.data),
  providers: (orbitId: string) => call<{ data: Provider[] }>("GET", `/api/v1/orbits/${orbitId}/providers`).then((r) => r.data),
  settings: (orbitId: string) => call<OrbitSettings>("GET", `/api/v1/orbits/${orbitId}/settings`),
  setSettings: (orbitId: string, s: OrbitSettings) => call<OrbitSettings>("PUT", `/api/v1/orbits/${orbitId}/settings`, s),
  compare: (orbitId: string, assistantId: string, body: CompareBody, on: ChatHandlers, signal: AbortSignal) =>
    streamChat(`/api/v1/orbits/${orbitId}/assistants/${assistantId}/compare`, true, body, on, signal),
  addProvider: (orbitId: string, b: { kind: ProviderKind; name: string; base_url: string; api_key: string; options?: Record<string, string> }) =>
    call<{ provider: Provider; models: Model[] }>("POST", `/api/v1/orbits/${orbitId}/providers`, b),
  deleteProvider: (orbitId: string, id: string) => call<void>("DELETE", `/api/v1/orbits/${orbitId}/providers/${id}`),
  models: (orbitId: string, id: string) =>
    call<{ data: Model[] }>("GET", `/api/v1/orbits/${orbitId}/providers/${id}/models`).then((r) => r.data),

  assistants: (orbitId: string) => call<{ data: Assistant[] }>("GET", `/api/v1/orbits/${orbitId}/assistants`).then((r) => r.data),
  createAssistant: (orbitId: string, name: string) => call<Assistant>("POST", `/api/v1/orbits/${orbitId}/assistants`, { name }),
  assistant: (orbitId: string, id: string) => call<Assistant>("GET", `/api/v1/orbits/${orbitId}/assistants/${id}`),
  updateAssistant: (orbitId: string, id: string, name: string, config: AssistantConfig) =>
    call<Assistant>("PUT", `/api/v1/orbits/${orbitId}/assistants/${id}`, { name, config }),
  deleteAssistant: (orbitId: string, id: string) => call<void>("DELETE", `/api/v1/orbits/${orbitId}/assistants/${id}`),
  conversations: (orbitId: string, id: string) =>
    call<{ data: Conversation[] }>("GET", `/api/v1/orbits/${orbitId}/assistants/${id}/conversations`).then((r) => r.data),
  messages: (orbitId: string, id: string, convId: string) =>
    call<{ data: ChatMessage[] }>("GET", `/api/v1/orbits/${orbitId}/assistants/${id}/conversations/${convId}/messages`).then(
      (r) => r.data,
    ),
  deleteConversation: (orbitId: string, id: string, convId: string) =>
    call<void>("DELETE", `/api/v1/orbits/${orbitId}/assistants/${id}/conversations/${convId}`),

  publish: (orbitId: string, id: string) => call<Assistant>("POST", `/api/v1/orbits/${orbitId}/assistants/${id}/publish`, {}),
  versions: (orbitId: string, id: string) =>
    call<{ data: Version[] }>("GET", `/api/v1/orbits/${orbitId}/assistants/${id}/versions`).then((r) => r.data),
  restoreVersion: (orbitId: string, id: string, versionId: string) =>
    call<Assistant>("POST", `/api/v1/orbits/${orbitId}/assistants/${id}/versions/${versionId}/restore`),
  setPublic: (orbitId: string, id: string, enabled: boolean, newLink = false) =>
    call<Assistant>("PUT", `/api/v1/orbits/${orbitId}/assistants/${id}/public`, { enabled, new_link: newLink }),
  apiKeys: (orbitId: string, id: string) =>
    call<{ data: APIKey[] }>("GET", `/api/v1/orbits/${orbitId}/assistants/${id}/api-keys`).then((r) => r.data),
  createAPIKey: (orbitId: string, id: string, name: string) =>
    call<{ key: APIKey; secret: string }>("POST", `/api/v1/orbits/${orbitId}/assistants/${id}/api-keys`, { name }),
  usage: (orbitId: string, month?: string) =>
    call<Usage>("GET", `/api/v1/orbits/${orbitId}/usage${month ? `?month=${month}` : ""}`),
  setBudget: (orbitId: string, limit: number) => call<void>("PUT", `/api/v1/orbits/${orbitId}/budget`, { limit }),
  prices: (orbitId: string) => call<{ data: ModelPrice[] }>("GET", `/api/v1/orbits/${orbitId}/prices`).then((r) => r.data),
  setPrice: (orbitId: string, b: { credential_id: string; model: string; input: number | null; output: number | null }) =>
    call<void>("PUT", `/api/v1/orbits/${orbitId}/prices`, b),
  deleteAPIKey: (orbitId: string, id: string, keyId: string) =>
    call<void>("DELETE", `/api/v1/orbits/${orbitId}/assistants/${id}/api-keys/${keyId}`),

  flows: (orbitId: string) => call<{ data: Flow[] }>("GET", flowPath(orbitId)).then((r) => r.data),
  flowKeys: (orbitId: string, id: string) =>
    call<{ data: APIKey[] }>("GET", `${flowPath(orbitId, id)}/api-keys`).then((r) => r.data),
  createFlowKey: (orbitId: string, id: string, name: string) =>
    call<{ key: APIKey; secret: string }>("POST", `${flowPath(orbitId, id)}/api-keys`, { name }),
  deleteFlowKey: (orbitId: string, id: string, keyId: string) => call<void>("DELETE", `${flowPath(orbitId, id)}/api-keys/${keyId}`),
  createFlow: (orbitId: string, b: { name: string; kind: FlowKind; credential_id?: string; model?: string; locale?: string }) =>
    call<Flow>("POST", flowPath(orbitId), b),
  flow: (orbitId: string, id: string) => call<Flow>("GET", flowPath(orbitId, id)),
  saveFlow: (orbitId: string, id: string, b: { revision: number; graph?: FlowGraph; name?: string; description?: string }) =>
    call<Flow>("PATCH", flowPath(orbitId, id), b),
  /** The draft's environment variables (secrets masked) and the system variables. */
  flowEnv: (orbitId: string, id: string) => call<{ env: FlowEnvVar[]; revision: number }>("GET", `${flowPath(orbitId, id)}/env`),
  /** Replaces the draft's variables. A secret sent without a value keeps its stored one. Bumps the draft revision. */
  saveFlowEnv: (orbitId: string, id: string, env: FlowEnvVar[]) =>
    call<{ env: FlowEnvVar[]; revision: number }>("PUT", `${flowPath(orbitId, id)}/env`, { env }),
  deleteFlow: (orbitId: string, id: string) => call<void>("DELETE", flowPath(orbitId, id)),
  publishFlow: (orbitId: string, id: string, notes = "") => call<Flow>("POST", `${flowPath(orbitId, id)}/publish`, { notes }),
  flowVersions: (orbitId: string, id: string) =>
    call<{ data: FlowVersion[] }>("GET", `${flowPath(orbitId, id)}/versions`).then((r) => r.data),
  flowVersion: (orbitId: string, id: string, versionId: string) =>
    call<FlowVersionDetail>("GET", `${flowPath(orbitId, id)}/versions/${versionId}`),
  runFlowStep: (orbitId: string, id: string, nodeId: string, body: { values: Record<string, Record<string, unknown>>; query?: string }) =>
    call<FlowStepResult>("POST", `${flowPath(orbitId, id)}/nodes/${nodeId}/run`, body),
  restoreFlow: (orbitId: string, id: string, versionId: string) =>
    call<Flow>("POST", `${flowPath(orbitId, id)}/versions/${versionId}/restore`),
  flowRuns: (orbitId: string, id: string, conversationId = "") =>
    call<{ data: FlowRunSummary[] }>(
      "GET",
      `${flowPath(orbitId, id)}/runs${conversationId ? `?conversation_id=${encodeURIComponent(conversationId)}&limit=200` : ""}`,
    ).then((r) => r.data),
  /** The whole outputs of a step whose trace holds only a preview. */
  flowNodeOutputs: (orbitId: string, id: string, runId: string, nodeRunId: string) =>
    call<unknown>("GET", `${flowPath(orbitId, id)}/runs/${runId}/nodes/${nodeRunId}/outputs`),
  /** The caller's latest console test run of the draft, or null: the variable inspector shows its values after a reload. */
  flowDraftRun: (orbitId: string, id: string) =>
    call<{ run: FlowRunDetail | null }>("GET", `${flowPath(orbitId, id)}/draft-run`).then((r) => r.run),
  flowRun: (orbitId: string, id: string, runId: string) => call<FlowRunDetail>("GET", `${flowPath(orbitId, id)}/runs/${runId}`),
  stopFlowRun: (orbitId: string, id: string, runId: string) => call<void>("POST", `${flowPath(orbitId, id)}/runs/${runId}/stop`, {}),
  flowWaits: (orbitId: string, id: string, status = "waiting") =>
    call<{ data: WaitRecord[] }>("GET", `${flowPath(orbitId, id)}/waits${status ? `?status=${encodeURIComponent(status)}` : ""}`).then((r) => r.data ?? []),
  respondWait: (orbitId: string, id: string, waitId: string, values: Record<string, unknown>) =>
    call<{ status: string }>("POST", `${flowPath(orbitId, id)}/waits/${waitId}/respond`, { values }),
  orbitChannels: (orbitId: string) => call<OrbitChannels>("GET", `/api/v1/orbits/${orbitId}/channels`),
  flowConversations: (orbitId: string, id: string) =>
    call<{ data: FlowConversation[] }>("GET", `${flowPath(orbitId, id)}/conversations`).then((r) => r.data),
  deleteFlowConversation: (orbitId: string, id: string, convId: string) =>
    call<void>("DELETE", `${flowPath(orbitId, id)}/conversations/${convId}`),
  runFlow: (
    orbitId: string,
    id: string,
    body: { inputs?: Record<string, unknown>; query?: string; conversation_id?: string },
    on: FlowRunHandlers,
    signal: AbortSignal,
  ) =>
    streamEvents(`${flowPath(orbitId, id)}/run`, body, signal, (type, d) => {
      const x = d as Record<string, unknown>;
      if (type === "start") on.start(String(x.run_id), String(x.conversation_id ?? ""));
      else if (type === "node") on.node(d as NodeRun);
      else if (type === "message") on.delta(String(x.delta));
      else if (type === "done") on.done(d as FlowRunResult);
      else if (type === "error") on.error(String(x.code), String(x.message));
    }),
};

const flowPath = (orbitId: string, id?: string) => `/api/v1/orbits/${orbitId}/flows${id ? `/${id}` : ""}`;

/** streamEvents posts a JSON body and reads the Server-Sent Events that answer it. */
async function streamEvents(path: string, body: unknown, signal: AbortSignal, onEvent: (type: string, data: unknown) => void): Promise<void> {
  const send = () =>
    fetch(path, {
      method: "POST",
      headers: { "Content-Type": "application/json", Accept: "text/event-stream", Authorization: `Bearer ${accessToken}` },
      body: JSON.stringify(body),
      credentials: "same-origin",
      signal,
    });
  let res = await send();
  if (res.status === 401) {
    if (!(await refresh())) {
      onSignedOut();
      throw new ApiError(401, "session_expired", "Session expired");
    }
    res = await send();
  }
  if (!res.ok || !res.body || !res.headers.get("Content-Type")?.startsWith("text/event-stream")) {
    await parse(res);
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

/** What a chat window needs: the console preview and the public page differ only here. */
export type ChatBackend = {
  conversations: () => Promise<Conversation[]>;
  messages: (convId: string) => Promise<ChatMessage[]>;
  send: (body: ChatBody, on: ChatHandlers, signal: AbortSignal) => Promise<void>;
};
export type ChatBody = { conversation_id?: string; query: string; inputs?: Record<string, string> };
export type ChatHandlers = {
  start: (conversationId: string, messageId: string) => void;
  delta: (text: string) => void;
  /** An agent step: a thought ends the text streamed so far; a tool step comes again when it finishes. */
  step?: (s: Step) => void;
  end: (e: ChatEnd) => void;
  error: (code: string, message: string) => void;
};

export function consoleChat(orbitId: string, assistantId: string): ChatBackend {
  return {
    conversations: () => api.conversations(orbitId, assistantId),
    messages: (convId) => api.messages(orbitId, assistantId, convId),
    send: (body, on, signal) => streamChat(`/api/v1/orbits/${orbitId}/assistants/${assistantId}/chat`, true, body, on, signal),
  };
}

/**
 * streamChat sends one message and streams the answer. Aborting the signal
 * stops generation on the server; the partial answer is kept there.
 */
async function streamChat(path: string, authed: boolean, body: ChatBody | CompareBody, on: ChatHandlers, signal: AbortSignal): Promise<void> {
  const send = () =>
    fetch(path, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Accept: "text/event-stream",
        ...(authed ? { Authorization: `Bearer ${accessToken}` } : {}),
      },
      body: JSON.stringify(body),
      credentials: "same-origin",
      signal,
    });
  let res = await send();
  if (res.status === 401 && authed) {
    if (!(await refresh())) {
      onSignedOut();
      throw new ApiError(401, "session_expired", "Session expired");
    }
    res = await send();
  }
  if (!res.ok || !res.body || !res.headers.get("Content-Type")?.startsWith("text/event-stream")) {
    await parse(res);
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
      let type = "";
      let data = "";
      for (const line of chunk.split("\n")) {
        if (line.startsWith("event: ")) type = line.slice(7);
        else if (line.startsWith("data: ")) data += line.slice(6);
      }
      if (!data) continue;
      const d = JSON.parse(data);
      if (type === "start") on.start(d.conversation_id, d.message_id);
      else if (type === "message") on.delta(d.delta);
      else if (type === "step") on.step?.(d);
      else if (type === "message_end") on.end(d);
      else if (type === "error") on.error(d.code, d.message);
    }
  }
}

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

// ---- notification channels ----

export type Channels = {
  email: { configured: boolean; from?: string };
  telegram: { configured: boolean; bot?: string };
};
export type TelegramChat = { id: string; title: string; type: string; username?: string };
export type ChannelResult = { ok: boolean; code?: string; message?: string };

const chan = (orbitId: string) => `/api/v1/orbits/${orbitId}/channels`;

export const notifyApi = {
  channels: (orbitId: string) => call<Channels>("GET", chan(orbitId)),
  connectTelegram: (orbitId: string, token: string) =>
    call<{ configured: boolean; bot: string }>("PUT", `${chan(orbitId)}/telegram`, { token }),
  disconnectTelegram: (orbitId: string) => call<void>("DELETE", `${chan(orbitId)}/telegram`),
  telegramChats: (orbitId: string) =>
    call<{ data: TelegramChat[] }>("GET", `${chan(orbitId)}/telegram/chats`).then((r) => r.data),
  test: (orbitId: string, b: { email?: string; telegram_chat?: string }) =>
    call<{ email?: ChannelResult; telegram?: ChannelResult }>("POST", `${chan(orbitId)}/test`, b),
};

// Exported for the Agents section (web/src/agents), which keeps its own API client.
export { call as apiCall, upload as apiUpload };
