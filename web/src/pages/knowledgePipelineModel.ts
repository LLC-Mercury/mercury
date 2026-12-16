// The knowledge pipeline as the console holds it, and the rules that keep it
// valid before it is sent. The server checks the same rules again.

export type StepType = "extract" | "clean" | "split" | "llm" | "metadata" | "embed";

export type CleanStep = {
  strip_whitespace: boolean;
  strip_urls: boolean;
  strip_emails: boolean;
  rules: { pattern: string; replace: string }[];
};
export type SplitStep = {
  mode: "general" | "parent_child";
  max_tokens: number;
  overlap: number;
  separator: string;
  parent: { by: "paragraph" | "whole"; max_tokens: number; separator: string };
};
export type LLMStep = {
  task: "summary" | "qa";
  credential_id: string;
  model: string;
  language: "auto" | "ru" | "en";
  per_chunk: number;
};
export type MetaPair = { key: string; value: string };

export type PipelineStep = {
  type: StepType;
  enabled: boolean;
  clean?: CleanStep;
  split?: SplitStep;
  llm?: LLMStep;
  metadata?: MetaPair[];
  /** Read-only facts from the server (the embedding model). */
  info?: { model?: string };
};

export type Pipeline = {
  version: number;
  default: boolean;
  steps: PipelineStep[];
  created_at?: string;
  /** Documents last processed with another version. */
  outdated: number;
};

export type PreviewChunk = {
  page: number;
  content: string;
  tokens: number;
  metadata?: Record<string, unknown>;
  parent?: string;
};
export type PipelinePreview = {
  chunks: PreviewChunk[];
  total: number;
  steps: { type: StepType; enabled: boolean; out: number; ms: number }[];
  model_limited?: boolean;
};

/** Steps a person can switch off: the others are always part of the pipeline. */
export const TOGGLEABLE: StepType[] = ["clean", "llm", "metadata"];

/** Steps that may trade places: both work on passages after the split. */
const MOVABLE: StepType[] = ["llm", "metadata"];

export const MAX_RULES = 20;
export const MAX_META = 20;
const KEY_RE = /^[a-z][a-z0-9_]{0,39}$/;
const BUILTIN = ["document_name", "uploaded_at", "document_id"];

export const isToggleable = (t: StepType) => TOGGLEABLE.includes(t);

/** canMove: extract stays first, embed last, clean and split in place; only the model and metadata steps swap. */
export function canMove(steps: PipelineStep[], i: number, dir: -1 | 1): boolean {
  const a = steps[i];
  const b = steps[i + dir];
  return !!a && !!b && MOVABLE.includes(a.type) && MOVABLE.includes(b.type);
}

export function moveStep(steps: PipelineStep[], i: number, dir: -1 | 1): PipelineStep[] {
  if (!canMove(steps, i, dir)) return steps;
  const next = steps.slice();
  [next[i], next[i + dir]] = [next[i + dir], next[i]];
  return next;
}

export function setStep(steps: PipelineStep[], i: number, patch: Partial<PipelineStep>): PipelineStep[] {
  return steps.map((s, k) => (k === i ? { ...s, ...patch } : s));
}

/** forServer drops what the server only reports. */
export function forServer(steps: PipelineStep[]): PipelineStep[] {
  return steps.map(({ info: _info, ...s }) => s);
}

/** sameSteps tells whether saving would change anything. */
export function sameSteps(a: PipelineStep[], b: PipelineStep[]): boolean {
  return JSON.stringify(forServer(a)) === JSON.stringify(forServer(b));
}

export type Problem = { step: StepType; code: "model" | "regex" | "regex_long" | "meta_key" | "meta_dup" | "qa_split" };

/** validate lists what would make the server refuse the pipeline. */
export function validate(steps: PipelineStep[]): Problem[] {
  const out: Problem[] = [];
  const split = steps.find((s) => s.type === "split")?.split;
  for (const s of steps) {
    if (s.type === "clean" && s.enabled) {
      for (const r of s.clean?.rules ?? []) {
        if (!r.pattern) continue;
        if (r.pattern.length > 200 || r.replace.length > 200) out.push({ step: "clean", code: "regex_long" });
        try {
          new RegExp(r.pattern);
        } catch {
          out.push({ step: "clean", code: "regex" });
        }
      }
    }
    if (s.type === "llm" && s.enabled) {
      if (!s.llm?.credential_id || !s.llm.model.trim()) out.push({ step: "llm", code: "model" });
      if (s.llm?.task === "qa" && split?.mode === "parent_child") out.push({ step: "llm", code: "qa_split" });
    }
    if (s.type === "metadata" && s.enabled) {
      const seen = new Set<string>();
      for (const p of s.metadata ?? []) {
        const k = p.key.trim();
        if (!k && !p.value.trim()) continue;
        if (!KEY_RE.test(k) || BUILTIN.includes(k)) out.push({ step: "metadata", code: "meta_key" });
        else if (seen.has(k)) out.push({ step: "metadata", code: "meta_dup" });
        seen.add(k);
      }
    }
  }
  return out;
}

/** withoutEmpty removes blank rules and pairs the person left behind. */
export function tidy(steps: PipelineStep[]): PipelineStep[] {
  return steps.map((s) => {
    if (s.clean) return { ...s, clean: { ...s.clean, rules: s.clean.rules.filter((r) => r.pattern !== "") } };
    if (s.metadata) return { ...s, metadata: s.metadata.filter((p) => p.key.trim() !== "" || p.value.trim() !== "") };
    return s;
  });
}
