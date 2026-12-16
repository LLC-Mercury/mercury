import { ApiError } from "./api";
import type { Strings } from "./i18n";
import { pluginErrorText } from "./plugins/errors";
import { securityErrorText } from "./security/errors";

const withDetail = new Set([
  "provider_error",
  "provider_unreachable",
  "connector_bad_spec",
  "connector_server_error",
  "connector_unreachable",
  "connector_no_server",
  "connector_oauth_metadata",
  "connector_oauth_registration",
  "connector_oauth_token",
  "connector_stdio_crashed",
  "connector_stdio_start",
]);

/** Turns an API error into a sentence that tells the user what to do. */
export function errorText(t: Strings, err: unknown): string {
  if (!(err instanceof ApiError)) return t.errors.network;
  const security = securityErrorText(err);
  if (security) return security;
  const plugin = pluginErrorText(err);
  if (plugin) return plugin;
  if (err.code === "validation" && err.field) {
    const field = (t.fields as Record<string, string>)[err.field] ?? err.field;
    const reason = (t.reasons as Record<string, string>)[err.reason ?? ""] ?? err.message;
    return `${t.errors.validation} «${field}»: ${reason}.`;
  }
  if (err.code === "plan_limit") return planLimitText(t, err.extra);
  return codeText(t, err.code, err.message);
}

/** The plan_limit error says which limit and how far the orbit is: name both, and that a higher plan is needed. */
export function planLimitText(t: Strings, extra?: Record<string, unknown>): string {
  const e = t.errors as Record<string, string>;
  const text = e[`plan_limit_${String(extra?.limit ?? "")}`] ?? e.plan_limit;
  const num = (v: unknown) => (typeof v === "number" ? String(Math.round(v * 100) / 100) : "");
  return text.replace("{used}", num(extra?.used)).replace("{max}", num(extra?.max));
}

/** Text for an error code, with the provider's own words where they help. */
export function codeText(t: Strings, code: string, detail?: string): string {
  const base = (t.errors as Record<string, string>)[code] ?? t.errors.unknown;
  return withDetail.has(code) && detail ? `${base} ${detail}` : base;
}
