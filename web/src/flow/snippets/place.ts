import type { FlowEdge, FlowGraph, FlowNode } from "../../api";
import { edgeId, handlesOf, NODE_W } from "../model";
import { instantiate, type Snippet } from "./snippetModel";

/**
 * Puts a snippet into a graph. With one step selected (not an End, not inside a
 * loop) the snippet goes to the right of it and, when it has a single entry
 * step, is connected after it; otherwise it goes at `fallback` (the middle of
 * the visible canvas). Returns the new graph and the new steps' ids.
 */
export function placeSnippet(
  g: FlowGraph,
  s: Snippet,
  mapping: Record<string, string>,
  after: FlowNode | undefined,
  fallback: { x: number; y: number },
): { graph: FlowGraph; ids: string[]; unmapped: number } {
  const anchor = after && after.type !== "end" && !after.parent ? after : undefined;
  const origin = anchor ? { x: anchor.position.x + (anchor.type === "loop" ? (anchor.size?.w ?? 420) : NODE_W) + 72, y: anchor.position.y } : fallback;
  const inst = instantiate(s, g, { origin, mapping });
  const edges: FlowEdge[] = [...g.edges, ...inst.edges];
  if (anchor && inst.heads.length === 1) {
    const head = inst.nodes.find((n) => n.id === inst.heads[0]);
    const h = handlesOf(anchor)[0];
    if (head && h && head.type !== "start") {
      const e: FlowEdge = { id: "", source: anchor.id, source_handle: h.id || undefined, target: head.id };
      e.id = edgeId(e);
      if (!edges.some((x) => x.id === e.id)) edges.push(e);
    }
  }
  return { graph: { ...g, nodes: [...g.nodes, ...inst.nodes], edges }, ids: inst.nodes.map((n) => n.id), unmapped: inst.unmapped.length };
}
