// Pure helpers of content moderation, without imports so they can be tested alone.

export type ModerationProvider = "keywords" | "model" | "api";
export type ModerationPoint = "input" | "output";

export const MAX_KEYWORDS = 100;
export const MAX_KEYWORD_LEN = 100;
export const MAX_PRESET_LEN = 1000;

/** parseKeywords turns the text box (one word or phrase per line, or comma separated) into a list: trimmed, without empty lines and duplicates (any case). */
export function parseKeywords(text: string): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const raw of text.split(/[\n,;]+/)) {
    const w = raw.trim().replace(/\s+/g, " ");
    if (!w) continue;
    const k = w.toLowerCase();
    if (seen.has(k)) continue;
    seen.add(k);
    out.push(w);
  }
  return out;
}

/** keywordProblem names what is wrong with the list, or "" when it is fine. */
export function keywordProblem(words: string[]): "" | "many" | "long" {
  if (words.length > MAX_KEYWORDS) return "many";
  if (words.some((w) => [...w].length > MAX_KEYWORD_LEN)) return "long";
  return "";
}

/** apiUrlProblem is true for an address the server would refuse: it must be http or https, without a login in it. */
export function apiUrlProblem(url: string): boolean {
  try {
    const u = new URL(url.trim());
    return !(u.protocol === "http:" || u.protocol === "https:") || u.username !== "" || u.password !== "";
  } catch {
    return true;
  }
}
