// Environment variables and system variables of a flow, without imports so the
// rules can be tested alone.

export type EnvType = "string" | "number" | "secret";

/** A variable as the server sends it. A secret's value never comes back: has_value says it is stored. */
export type EnvVar = { id?: string; name: string; type: EnvType; value: string; has_value?: boolean };

export const ENV_NAME_RE = /^[A-Za-z_][A-Za-z0-9_]{0,63}$/;
export const MAX_ENV = 50;
export const ENV_TYPES: EnvType[] = ["string", "number", "secret"];

export type EnvIssueCode = "bad_name" | "duplicate" | "bad_number" | "too_many";
export type EnvIssue = { index: number; code: EnvIssueCode };

/** envIssues checks the list the way the server does; index -1 is about the list as a whole. */
export function envIssues(list: EnvVar[]): EnvIssue[] {
  const out: EnvIssue[] = [];
  if (list.length > MAX_ENV) out.push({ index: -1, code: "too_many" });
  const seen = new Set<string>();
  list.forEach((v, index) => {
    if (!ENV_NAME_RE.test(v.name)) out.push({ index, code: "bad_name" });
    else if (seen.has(v.name)) out.push({ index, code: "duplicate" });
    seen.add(v.name);
    if (v.type === "number" && (v.value.trim() === "" || !Number.isFinite(Number(v.value)))) out.push({ index, code: "bad_number" });
  });
  return out;
}

/** envPayload is what to send: a secret that was not retyped goes without a value, and the server keeps the stored one. */
export function envPayload(list: EnvVar[]): EnvVar[] {
  return list.map((v) => {
    const o: EnvVar = { name: v.name.trim(), type: v.type, value: v.type === "secret" && v.has_value && v.value === "" ? "" : v.value };
    if (v.id) o.id = v.id;
    return o;
  });
}

/** The next free name for a new variable: VAR, VAR_2, … */
export function newEnvName(list: EnvVar[]): string {
  const taken = new Set(list.map((v) => v.name));
  if (!taken.has("VAR")) return "VAR";
  for (let i = 2; ; i++) if (!taken.has(`VAR_${i}`)) return `VAR_${i}`;
}

/** Changing the type of a secret that already has a stored value drops that value: it must be retyped. */
export function withType(v: EnvVar, type: EnvType): EnvVar {
  if (v.type === type) return v;
  return { ...v, type, value: v.type === "secret" ? "" : v.value, has_value: type === "secret" ? v.has_value : undefined };
}

export type SysVar = { name: string; type: "string" | "number"; chatOnly?: boolean; legacy?: boolean };

/** The system variables, read only. Keep in step with flow.SystemVariables on the server. */
export const SYSTEM_VARS: SysVar[] = [
  { name: "run_id", type: "string" },
  { name: "flow_id", type: "string" },
  { name: "app_version", type: "string" },
  { name: "user_id", type: "string" },
  { name: "source", type: "string" },
  { name: "timestamp", type: "number" },
  { name: "query", type: "string", chatOnly: true },
  { name: "conversation_id", type: "string", chatOnly: true },
  { name: "dialogue_count", type: "number", chatOnly: true },
  { name: "user", type: "string", legacy: true },
  { name: "now", type: "string", legacy: true },
];

/** The system variables a flow of this kind has. */
export function systemVarsFor(kind: string): SysVar[] {
  return SYSTEM_VARS.filter((s) => !s.chatOnly || kind === "chat");
}
