// Pure helpers of the Python page: what to show and how often to ask.
import type { PyJob, PyRuntime } from "./client.ts";

/**
 * Checks a package spec the way the server does (PEP 508 name, optional
 * extras, optional version specifiers; no URLs, paths, options or markers),
 * so a typo is caught before the request. The server stays the judge.
 * It returns "" when the spec looks fine, else the kind of problem.
 */
export type SpecProblem = "" | "empty" | "long" | "option" | "url" | "name" | "version";

const NAME = "[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?";
const nameRe = new RegExp(`^${NAME}`);
const extrasRe = new RegExp(`^\\[\\s*(?:${NAME}(?:\\s*,\\s*${NAME})*)?\\s*\\]`);
const clauseRe = /^(~=|===|==|!=|<=|>=|<|>)\s*[A-Za-z0-9][A-Za-z0-9.*+!_-]*$/;

export function specProblem(input: string): SpecProblem {
  const s = input.trim();
  if (s === "") return "empty";
  if (s.length > 200) return "long";
  if (s.startsWith("-")) return "option";
  const name = nameRe.exec(s)?.[0];
  if (!name) return "name";
  let rest = s.slice(name.length).trim();
  if (rest.startsWith("[")) {
    const m = extrasRe.exec(rest);
    if (!m) return "name";
    rest = rest.slice(m[0].length).trim();
  }
  if (rest === "") return "";
  if (/[;@:/\\]/.test(rest)) return "url";
  for (const c of rest.split(",")) if (!clauseRe.test(c.trim())) return "version";
  return "";
}

/** A job that has not ended. */
export const jobActive = (j: Pick<PyJob, "state">) => j.state === "queued" || j.state === "running";

/** How long to wait before asking the server again; null means do not poll. */
export function pollDelay(rt: Pick<PyRuntime, "state"> | undefined, jobs: Pick<PyJob, "state">[]): number {
  if (rt?.state === "installing" || jobs.some(jobActive)) return 1500;
  return 8000;
}

/** The percent of an install, kept within 0..100 for a progress bar. */
export const clampPercent = (n: number) => (Number.isFinite(n) ? Math.max(0, Math.min(100, Math.round(n))) : 0);

/** The job whose log to show: the one chosen, else the newest still running, else the newest. Jobs come newest first. */
export function pickJob<T extends Pick<PyJob, "id" | "state">>(jobs: T[], chosen: string | null): T | undefined {
  return jobs.find((j) => j.id === chosen) ?? jobs.find(jobActive) ?? jobs[0];
}
