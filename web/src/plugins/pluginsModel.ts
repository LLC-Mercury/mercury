import type { DebugKey, InstallPolicy, PluginSettings } from "./pluginsApi";

// Pure helpers of the plugin pages (tested in pluginsModel.test.ts).

export const INSTALL_POLICIES: InstallPolicy[] = ["owners", "admins", "editors"];

/** Roles that may install plugins under a policy (the console hides what a role may not do). */
export function canInstall(role: string, policy: InstallPolicy): boolean {
  const rank: Record<string, number> = { viewer: 1, editor: 2, admin: 3, owner: 4 };
  const need: Record<InstallPolicy, number> = { owners: 4, admins: 3, editors: 2 };
  return (rank[role] ?? 0) >= need[policy];
}

export function sameSettings(a: PluginSettings, b: PluginSettings): boolean {
  return a.install_policy === b.install_policy && a.debug_policy === b.debug_policy;
}

/** The hours a key may be asked for: up to the server's limit. */
export function lifetimeChoices(maxHours: number): number[] {
  return [1, 24, 72, 168].filter((h) => h <= maxHours).concat(maxHours > 0 && ![1, 24, 72, 168].includes(maxHours) ? [maxHours] : []);
}

/** Whole hours left until the key expires, 0 when it already has. */
export function hoursLeft(key: Pick<DebugKey, "expires_at">, now: number = Date.now()): number {
  return Math.max(0, Math.ceil((new Date(key.expires_at).getTime() - now) / 3_600_000));
}

/** Shell-quotes a value for the command line shown to developers. */
export function shellQuote(v: string): string {
  return /^[A-Za-z0-9_@%+=:,./-]+$/.test(v) ? v : `'${v.replace(/'/g, `'\\''`)}'`;
}

/** The mercuryctl lines a developer copies: one upload, and a watch loop. */
export function debugCommands(url: string, key: string, file = "plugin.wasm"): { once: string; watch: string } {
  const base = `mercuryctl plugin debug -url ${shellQuote(url)} -key ${shellQuote(key)}`;
  return { once: `${base} ${shellQuote(file)}`, watch: `${base} -watch ${shellQuote(file)}` };
}

/** Whether a status code is a success for the calls table. */
export function statusClass(status: number): "ok" | "warn" | "bad" {
  if (status >= 500) return "bad";
  if (status >= 400) return "warn";
  return "ok";
}

/** Human size of a byte count. */
export function humanBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(n < 10 * 1024 ? 1 : 0)} KB`;
  return `${(n / 1024 / 1024).toFixed(1)} MB`;
}
