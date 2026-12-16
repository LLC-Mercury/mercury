import { ApiError } from "../api";
import { pluginsText } from "./pluginsStrings";

function currentLang(): string {
  const saved = localStorage.getItem("mercury.lang");
  if (saved === "ru" || saved === "en") return saved;
  return navigator.language.toLowerCase().startsWith("ru") ? "ru" : "en";
}

/** Words for the errors of plugin debugging and endpoints, or null for any other error. */
export function pluginErrorText(err: unknown, lang: string = currentLang()): string | null {
  if (!(err instanceof ApiError)) return null;
  return pluginsText(lang).codes[err.code] ?? null;
}
