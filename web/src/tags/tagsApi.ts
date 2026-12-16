import { ApiError, apiCall } from "../api";
import type { TagColor } from "./tagModel";

// API calls of app tags. They live here, not in api.ts, so the feature is self-contained.

export type Tag = { id: string; orbit_id: string; name: string; color: TagColor | ""; apps: number; created_at: string };

const o = (orbitId: string) => `/api/v1/orbits/${orbitId}`;

export const tagsApi = {
  list: (orbitId: string) => apiCall<{ data: Tag[]; colors: string[] }>("GET", `${o(orbitId)}/tags`).then((r) => r.data),
  create: (orbitId: string, name: string, color = "") => apiCall<Tag>("POST", `${o(orbitId)}/tags`, { name, color }),
  update: (orbitId: string, id: string, patch: { name?: string; color?: string }) => apiCall<Tag>("PATCH", `${o(orbitId)}/tags/${id}`, patch),
  remove: (orbitId: string, id: string) => apiCall<void>("DELETE", `${o(orbitId)}/tags/${id}`),
  /** Replaces the tags of an assistant (any kind) or a flow. */
  setAppTags: (orbitId: string, kind: "assistant" | "flow", appId: string, tagIds: string[]) =>
    apiCall<{ tag_ids: string[] }>("PUT", `${o(orbitId)}/${kind === "assistant" ? "assistants" : "flows"}/${appId}/tags`, { tag_ids: tagIds }).then((r) => r.tag_ids),
  duplicate: (orbitId: string, appId: string) => apiCall<{ id: string; kind: string; name: string }>("POST", `${o(orbitId)}/apps/${appId}/duplicate`),
};

/** The error codes only tags have; null for anything else. */
export function tagErrorCode(err: unknown): "tag_name_taken" | "too_many_tags" | null {
  if (err instanceof ApiError && (err.code === "tag_name_taken" || err.code === "too_many_tags")) return err.code;
  return null;
}
