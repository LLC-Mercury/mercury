import type { AgentConfigFull, Proposal } from "./agentsApi";

/** The agent as the editor holds it: the name and the config, saved together. */
export type Draft = { name: string; config: AgentConfigFull };

export type ProposalKey = keyof Proposal;

export type Change = {
  key: ProposalKey;
  /** What the person sees now and what the model proposes, as text. */
  before: string;
  after: string;
  /** Lists are shown as added and removed names instead of two blobs. */
  added?: string[];
  removed?: string[];
};

/** Names for ids, so a diff reads "CRM" and not a UUID. */
export type Names = { skills: Record<string, string>; connectors: Record<string, string>; libraries: Record<string, string> };

export const DEFAULT_STRATEGY = "function_calling";
export const DEFAULT_STEPS = 6;

const order: ProposalKey[] = [
  "name", "role", "description", "icon", "prompt", "greeting", "strategy", "max_steps", "skills", "connectors", "libraries",
];

function currentList(d: Draft, key: "skills" | "connectors" | "libraries"): string[] {
  const c = d.config;
  if (key === "skills") return c.agent?.skills ?? [];
  if (key === "connectors") return (c.agent?.tools ?? []).map((r) => r.connector);
  return c.knowledge?.libraries ?? [];
}

function currentValue(d: Draft, key: Exclude<ProposalKey, "skills" | "connectors" | "libraries">): string {
  const c = d.config;
  switch (key) {
    case "name":
      return d.name;
    case "role":
      return c.profile?.role ?? "";
    case "description":
      return c.profile?.description ?? "";
    case "icon":
      return c.profile?.icon ?? "";
    case "prompt":
      return c.prompt;
    case "greeting":
      return c.greeting;
    case "strategy":
      return c.agent?.strategy || DEFAULT_STRATEGY;
    case "max_steps":
      return String(c.agent?.max_steps || DEFAULT_STEPS);
  }
}

/** The proposed fields that differ from the draft, in a fixed order. */
export function proposalChanges(d: Draft, p: Proposal, names: Names): Change[] {
  const out: Change[] = [];
  for (const key of order) {
    const v = p[key];
    if (v === undefined || v === null) continue;
    if (key === "skills" || key === "connectors" || key === "libraries") {
      const next = v as string[];
      const now = currentList(d, key);
      const label = (id: string) => names[key][id] ?? id;
      const added = next.filter((id) => !now.includes(id)).map(label);
      const removed = now.filter((id) => !next.includes(id)).map(label);
      if (added.length || removed.length) {
        out.push({ key, before: now.map(label).join(", "), after: next.map(label).join(", "), added, removed });
      }
      continue;
    }
    if (v === "" || v === 0) continue; // empty means "leave as is"
    const after = String(v);
    const before = currentValue(d, key);
    if (before !== after) out.push({ key, before, after });
  }
  return out;
}

/** Applies the chosen fields of a proposal to the draft. */
export function applyProposal(d: Draft, p: Proposal, keys: ReadonlySet<ProposalKey>): Draft {
  const c: AgentConfigFull = { ...d.config, kind: "agent", agent: { tools: [], ...d.config.agent } };
  let name = d.name;
  const profile = { ...c.profile };
  const has = (k: ProposalKey) => keys.has(k) && p[k] !== undefined && p[k] !== null;
  if (has("name") && p.name) name = p.name;
  if (has("role")) profile.role = p.role;
  if (has("description")) profile.description = p.description;
  if (has("icon")) profile.icon = p.icon;
  c.profile = profile;
  if (has("prompt") && p.prompt) c.prompt = p.prompt;
  if (has("greeting") && p.greeting) c.greeting = p.greeting;
  const agent = c.agent!;
  if (has("strategy") && p.strategy) agent.strategy = p.strategy === DEFAULT_STRATEGY ? undefined : p.strategy;
  if (has("max_steps") && p.max_steps) agent.max_steps = p.max_steps;
  if (has("skills")) agent.skills = [...(p.skills ?? [])];
  if (has("connectors")) {
    const old = new Map((d.config.agent?.tools ?? []).map((r) => [r.connector, r]));
    agent.tools = (p.connectors ?? []).map((id) => old.get(id) ?? { connector: id });
  }
  if (has("libraries")) c.knowledge = { ...c.knowledge, libraries: [...(p.libraries ?? [])] };
  return { name, config: c };
}
