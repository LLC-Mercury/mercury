/** A field of the start form, as far as the run panel needs it. */
export type RunField = { name: string; type: string; options?: string[]; default?: string };

/**
 * The start form's defaults the server would apply to a field left out, as form values:
 * only for fields the form has no value for yet, so what a person typed is never replaced.
 * Checkbox fields take no default (the server ignores it too).
 */
export function withDefaults(fields: RunField[], current: Record<string, unknown>): Record<string, unknown> {
  let next: Record<string, unknown> | null = null;
  for (const f of fields) {
    if (!f.default || f.type === "checkbox") continue;
    if (current[f.name] !== undefined && current[f.name] !== null && current[f.name] !== "") continue;
    let v: unknown = f.default;
    if (f.type === "number") {
      const n = Number(f.default);
      if (!Number.isFinite(n)) continue;
      v = n;
    } else if (f.type === "select" && f.options && !f.options.includes(f.default)) {
      continue;
    }
    next ??= { ...current };
    next[f.name] = v;
  }
  return next ?? current;
}

/** One step of a run, as far as the node marks need it. */
export type MarkStep = { node_id: string; status: string; ms?: number; handle?: string };
export type NodeMark = { status: string; count: number; failed: number; ms: number; handle?: string };

/**
 * What each node shows on the canvas after a run: the status (running wins, then failed),
 * how many times it ran (a node inside a loop runs once per iteration), how many of those
 * failed, and the time.
 */
export function markNodes(steps: MarkStep[]): Map<string, NodeMark> {
  const out = new Map<string, NodeMark>();
  for (const n of steps) {
    const cur = out.get(n.node_id);
    const status = cur?.status === "running" || n.status === "running" ? (n.status === "running" ? "running" : cur!.status) : n.status;
    out.set(n.node_id, {
      status: cur && cur.status === "failed" ? "failed" : status,
      count: (cur?.count ?? 0) + (n.status === "succeeded" || n.status === "failed" ? 1 : 0),
      failed: (cur?.failed ?? 0) + (n.status === "failed" ? 1 : 0),
      ms: (cur?.ms ?? 0) + (n.ms || 0),
      handle: n.handle ?? cur?.handle,
    });
  }
  return out;
}

/** The kind of words for a badge: a mix of failed and succeeded iterations is "1 of 4 failed", not "failed x4". */
export function isPartialFailure(m: { count: number; failed: number }): boolean {
  return m.failed > 0 && m.failed < m.count;
}
