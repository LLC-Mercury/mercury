// Checks an allowlist entry the way the server does (an address or a CIDR
// range, IPv4 or IPv6) so a typo shows next to its row before saving. The
// server stays the judge; this only avoids a round trip.

export type EntryProblem = "empty" | "format" | "prefix" | "spaces";

function isIPv4(s: string): boolean {
  const parts = s.split(".");
  return parts.length === 4 && parts.every((p) => /^(0|[1-9]\d{0,2})$/.test(p) && Number(p) <= 255);
}

function isIPv6(s: string): boolean {
  if (!/^[0-9a-fA-F:.]+$/.test(s) || s.includes(":::")) return false;
  const doubles = s.split("::").length - 1;
  if (doubles > 1) return false;
  let groups = s.split(":");
  if (doubles === 1) {
    // "::" splits into empty strings at its place; drop them.
    const [head, tail] = s.split("::");
    groups = [...(head ? head.split(":") : []), ...(tail ? tail.split(":") : [])];
  } else if (groups.some((g) => g === "")) {
    return false;
  }
  let count = 0;
  for (let i = 0; i < groups.length; i++) {
    const g = groups[i];
    if (i === groups.length - 1 && g.includes(".")) {
      if (!isIPv4(g)) return false;
      count += 2;
    } else if (/^[0-9a-fA-F]{1,4}$/.test(g)) {
      count += 1;
    } else {
      return false;
    }
  }
  return doubles === 1 ? count < 8 : count === 8;
}

/** Why an entry is not an address or range; null when it is fine. */
export function entryProblem(raw: string): EntryProblem | null {
  const s = raw.trim();
  if (s === "") return "empty";
  if (/[\s,;]/.test(s)) return "spaces";
  const [addr, bits, extra] = s.split("/");
  if (extra !== undefined) return "format";
  const v4 = isIPv4(addr);
  const v6 = !v4 && isIPv6(addr);
  if (!v4 && !v6) return "format";
  if (bits !== undefined) {
    if (!/^\d{1,3}$/.test(bits)) return "prefix";
    if (Number(bits) > (v4 ? 32 : 128)) return "prefix";
  }
  return null;
}

/** Splits pasted text into entries: one per line (or separated by commas, semicolons or spaces); "# note" after an entry is kept. */
export function parsePasted(text: string): { cidr: string; note: string }[] {
  const out: { cidr: string; note: string }[] = [];
  for (const line of text.split(/\r?\n/)) {
    const [body, ...rest] = line.split("#");
    const note = rest.join("#").trim();
    const items = body.split(/[\s,;]+/).filter(Boolean);
    items.forEach((cidr, i) => out.push({ cidr, note: i === 0 ? note : "" }));
  }
  return out;
}
