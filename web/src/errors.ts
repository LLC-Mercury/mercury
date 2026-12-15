import { ApiError } from "./api";
import type { Strings } from "./i18n";

/** Turns an API error into a sentence that tells the user what to do. */
export function errorText(t: Strings, err: unknown): string {
  if (!(err instanceof ApiError)) return t.errors.network;
  if (err.code === "validation" && err.field) {
    const field = (t.fields as Record<string, string>)[err.field] ?? err.field;
    const reason = (t.reasons as Record<string, string>)[err.reason ?? ""] ?? err.message;
    return `${t.errors.validation} «${field}»: ${reason}.`;
  }
  return (t.errors as Record<string, string>)[err.code] ?? t.errors.unknown;
}
