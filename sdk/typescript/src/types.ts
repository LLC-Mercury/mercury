// Shapes the server sends. Field names are exactly as on the wire (snake_case).

export interface Usage {
  input_tokens: number;
  output_tokens: number;
}

/** GET /api/v1/service/app */
export interface AppInfo {
  name: string;
  greeting: string;
  /** Names of the {{variables}} the assistant's instruction expects in `inputs`. */
  variables: string[];
}

/** A library passage the answer was given with. */
export interface Citation {
  n: number;
  document_id: string;
  document_name: string;
  library_id: string;
  page?: number;
  score: number;
  content: string;
}

/** One thing an agent did on the way to its answer. */
export interface Step {
  id: string;
  /** "thought" (text the model said before calling tools) or "tool". */
  kind: string;
  text?: string;
  tool?: string;
  title?: string;
  source?: string;
  args?: unknown;
  output?: string;
  /** For tool steps: "running", then "done" or "error" (same id). */
  status?: string;
  ms?: number;
}

/** A finished assistant turn (blocking answer or the `message_end` event). */
export interface ChatResult {
  conversation_id: string;
  message_id: string;
  /** "done", "stopped" or "error". */
  status: string;
  /** The answer text. Empty in the stream's end event: it came as deltas. */
  answer?: string;
  usage: Usage;
  /** Cost in US dollars; null when the model has no price. */
  cost: number | null;
  latency_ms: number;
  model?: string;
  fallback?: boolean;
  citations?: Citation[];
  steps?: Step[];
  /** Set when a ready answer was given instead of the model's. */
  annotated?: boolean;
}

/** GET /api/v1/service/conversations */
export interface Conversation {
  id: string;
  title: string;
  inputs: Record<string, string>;
  created_at: string;
  updated_at: string;
}

/** GET /api/v1/service/conversations/{id}/messages */
export interface Message {
  id: string;
  query: string;
  answer: string;
  status: string;
  error?: string;
  model: string;
  tokens_in: number;
  tokens_out: number;
  latency_ms: number;
  cost: number | null;
  citations?: Citation[];
  steps?: Step[];
  annotated?: boolean;
  rating?: number;
  created_at: string;
}

/** Events of an assistant stream. */
export type ChatEvent =
  | { type: "start"; conversation_id: string; message_id: string }
  /** A piece of text. After a `step` of kind "thought", text streamed so far was not the answer. */
  | { type: "delta"; text: string }
  | { type: "step"; step: Step }
  | { type: "end"; result: ChatResult }
  /** The turn failed after it had started. An `end` event may still follow. */
  | { type: "error"; code: string; message: string };

/** A node of a flow starting, finishing, failing or being skipped. */
export interface NodeEvent {
  id: string;
  node_id: string;
  node_type: string;
  title: string;
  parent?: string;
  iteration?: number;
  /** running | succeeded | failed | skipped | stopped | retrying */
  status: string;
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
}

/**
 * How a run ended. "waiting" means it paused at a «wait for a person» step:
 * it is not finished, `waits` tells who is asked and where.
 */
export type RunStatus = "succeeded" | "failed" | "stopped" | "waiting";

/** A «wait for a person» step a paused run is waiting on. */
export interface RunWait {
  id: string;
  node_id: string;
  title: string;
  /** The form the person answers in. */
  link: string;
  /** RFC 3339; the step gives up after this. */
  expires_at?: string;
}

/** A finished or paused flow run (blocking answer or the `done` event). */
export interface RunResult {
  run_id: string;
  /** Set for chat flows. */
  conversation_id?: string;
  /** "succeeded", "failed", "stopped" or "waiting" (paused for a person; see `waits`). */
  status: RunStatus | (string & {});
  /** Set when status is "waiting": the steps that wait for a person. */
  waits?: RunWait[];
  outputs: Record<string, unknown>;
  /** Text of the Answer steps (chat flows). */
  answer?: string;
  error?: string;
  error_code?: string;
  error_node?: string;
  usage: Usage;
  cost?: number;
  steps: number;
  elapsed_ms: number;
}

/** Events of a flow stream. */
export type FlowEvent =
  | { type: "start"; run_id: string; conversation_id: string }
  | { type: "node"; node: NodeEvent }
  /** A piece of answer text. */
  | { type: "delta"; text: string }
  | { type: "done"; result: RunResult }
  /** The run broke on the server side; no `done` follows. */
  | { type: "error"; code: string; message: string };
