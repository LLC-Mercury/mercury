// Pure helpers of app tags and the author filter, without imports so they can be tested alone.

export const TAG_COLORS = ["gray", "red", "orange", "yellow", "green", "teal", "blue", "purple", "pink"] as const;
export type TagColor = (typeof TAG_COLORS)[number];

export const MAX_TAGS_PER_APP = 10;
export const MAX_TAG_NAME = 32;
export const MAX_TAGS_PER_ORBIT = 100;

export type TagLike = { id: string; name: string; color?: string };
export type Taggable = { tag_ids?: string[]; created_by?: string };

/** The author filter: everyone, the signed-in person, or one account id. */
export type Author = "all" | "me" | (string & {});

/** Reads a comma-separated list from the address: trimmed, no empty parts, no repeats. */
export function parseIds(raw: string | null | undefined): string[] {
  const out: string[] = [];
  for (const part of (raw ?? "").split(",")) {
    const id = part.trim();
    if (id && !out.includes(id)) out.push(id);
  }
  return out;
}

/** The value to put in the address; null removes the parameter. */
export function formatIds(ids: string[]): string | null {
  return ids.length ? ids.join(",") : null;
}

export function parseAuthor(raw: string | null | undefined): Author {
  const v = (raw ?? "").trim();
  return v === "" || v === "all" ? "all" : v;
}

export function formatAuthor(a: Author): string | null {
  return a === "all" ? null : a;
}

/** Adds the id when it is not chosen, removes it when it is. */
export function toggleId(ids: string[], id: string): string[] {
  return ids.includes(id) ? ids.filter((x) => x !== id) : [...ids, id];
}

/** Keeps the chosen ids that still name a tag, so a link to a deleted tag does not hide everything. */
export function knownIds(chosen: string[], tags: TagLike[]): string[] {
  const have = new Set(tags.map((t) => t.id));
  return chosen.filter((id) => have.has(id));
}

/** A match needs any one of the chosen tags; nothing chosen matches everything. */
export function matchesTags(appTagIds: string[] | undefined, chosen: string[]): boolean {
  if (chosen.length === 0) return true;
  return (appTagIds ?? []).some((id) => chosen.includes(id));
}

/** "me" is the signed-in account; an app whose maker is unknown matches only "all". */
export function matchesAuthor(createdBy: string | undefined, author: Author, me: string): boolean {
  if (author === "all") return true;
  if (!createdBy) return false;
  return author === "me" ? me !== "" && createdBy === me : createdBy === author;
}

export function filterApps<T extends Taggable>(apps: T[], f: { tags: string[]; author: Author; me: string }): T[] {
  return apps.filter((a) => matchesTags(a.tag_ids, f.tags) && matchesAuthor(a.created_by, f.author, f.me));
}

/** A tag name as typed: trimmed, inner whitespace collapsed. */
export function cleanTagName(s: string): string {
  return s.trim().replace(/\s+/g, " ");
}

export function sameName(a: string, b: string): boolean {
  return cleanTagName(a).toLowerCase() === cleanTagName(b).toLowerCase();
}

/**
 * What the tag picker offers for what was typed: the tags whose name contains
 * it, and whether "create" fits (a valid name that no tag has, with room left).
 */
export function suggest<T extends TagLike>(tags: T[], typed: string, orbitFull = false): { matches: T[]; create: string | null } {
  const name = cleanTagName(typed);
  const needle = name.toLowerCase();
  const matches = tags.filter((t) => !needle || t.name.toLowerCase().includes(needle));
  const exists = tags.some((t) => sameName(t.name, name));
  const create = name && [...name].length <= MAX_TAG_NAME && !exists && !orbitFull ? name : null;
  return { matches, create };
}

/** Whether another tag can still be put on an app that has `have` of them. */
export function canAddTag(have: number): boolean {
  return have < MAX_TAGS_PER_APP;
}

/** The tags of an app, in the orbit's order, skipping ids that no longer exist. */
export function tagsOf<T extends TagLike>(app: Taggable, tags: T[]): T[] {
  const ids = new Set(app.tag_ids ?? []);
  return tags.filter((t) => ids.has(t.id));
}
