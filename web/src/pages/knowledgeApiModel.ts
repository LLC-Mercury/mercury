// Pure helpers of the Knowledge API page: the key form, expiry and the example
// request. Kept apart from the component so node can test them.

export type KnowledgeKey = {
  id: string;
  name: string;
  prefix: string;
  access: "read" | "write";
  all_bases: boolean;
  library_ids: string[];
  expires_at?: string;
  expired: boolean;
  calls: number;
  created_at: string;
  last_used_at?: string;
};

export type KeyForm = {
  name: string;
  access: "read" | "write";
  allBases: boolean;
  libraryIds: string[];
  /** A date from <input type="date"> (YYYY-MM-DD) or empty for no expiry. */
  expires: string;
};

export type KeyBody = {
  name: string;
  access: "read" | "write";
  all_bases: boolean;
  library_ids?: string[];
  expires_at?: string;
};

export const MAX_KEYS = 20;
export const MAX_NAME = 60;

export const emptyForm = (): KeyForm => ({ name: "", access: "read", allBases: true, libraryIds: [], expires: "" });

/** The end of the chosen day in the person's time zone, as an RFC 3339 time. */
export function expiryISO(date: string): string | undefined {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(date);
  if (!m) return undefined;
  const d = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]), 23, 59, 59);
  return Number.isNaN(d.getTime()) ? undefined : d.toISOString();
}

export type FormProblem = "name" | "bases" | "expiry";

/** What is wrong with the form, if anything. */
export function formProblem(f: KeyForm, now: Date = new Date()): FormProblem | null {
  const name = f.name.trim();
  if (name === "" || [...name].length > MAX_NAME) return "name";
  if (!f.allBases && f.libraryIds.length === 0) return "bases";
  if (f.expires !== "") {
    const iso = expiryISO(f.expires);
    if (!iso || new Date(iso).getTime() <= now.getTime()) return "expiry";
  }
  return null;
}

export function keyBody(f: KeyForm): KeyBody {
  const body: KeyBody = { name: f.name.trim(), access: f.access, all_bases: f.allBases };
  if (!f.allBases) body.library_ids = [...f.libraryIds];
  const exp = f.expires ? expiryISO(f.expires) : undefined;
  if (exp) body.expires_at = exp;
  return body;
}

export type ExpiryState = "none" | "active" | "soon" | "expired";

/** soon: within a week. */
export function expiryState(k: Pick<KnowledgeKey, "expires_at" | "expired">, now: Date = new Date()): ExpiryState {
  if (k.expired) return "expired";
  if (!k.expires_at) return "none";
  const left = new Date(k.expires_at).getTime() - now.getTime();
  if (left <= 0) return "expired";
  return left <= 7 * 24 * 3600 * 1000 ? "soon" : "active";
}

/** Bases of a key's scope that still exist, for showing their names. */
export function scopeNames(k: Pick<KnowledgeKey, "all_bases" | "library_ids">, names: Record<string, string>): string[] {
  if (k.all_bases) return [];
  return k.library_ids.map((id) => names[id]).filter((n): n is string => !!n);
}

export const endpointBase = (origin: string) => `${origin.replace(/\/+$/, "")}/api/v1/service/knowledge`;

/** The example request: a search, with a key and a base. */
export function exampleRequest(origin: string, key: string, baseId: string, query: string): string {
  return [
    `curl ${endpointBase(origin)}/bases/${baseId}/search \\`,
    `  -H "Authorization: Bearer ${key}" \\`,
    `  -H "Content-Type: application/json" \\`,
    `  -d '${JSON.stringify({ query, top_k: 5, score_threshold: 0.3 })}'`,
  ].join("\n");
}

/** The first key can be created only while there is room. */
export const canCreate = (keys: readonly unknown[]) => keys.length < MAX_KEYS;
