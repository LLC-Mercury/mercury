import { ApiError } from "../api";
import { securityText } from "./securityStrings";

function currentLang(): string {
  const saved = localStorage.getItem("mercury.lang");
  if (saved === "ru" || saved === "en") return saved;
  return navigator.language.toLowerCase().startsWith("ru") ? "ru" : "en";
}

/**
 * Words for the errors of the security features, or null for any other error.
 * file_rejected says which rule refused the file (error.reason); the sentence
 * is built here so it follows the console language.
 */
export function securityErrorText(err: unknown, lang: string = currentLang()): string | null {
  if (!(err instanceof ApiError)) return null;
  const s = securityText(lang);
  if (err.code === "file_rejected") {
    const why = s.rules[err.reason ?? ""] ?? err.message;
    return `${s.rejected}: ${why}.`;
  }
  return s.ip.codes[err.code] ?? null;
}
