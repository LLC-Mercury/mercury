import { request } from "../../api";
import type { FlowEdge, FlowNode } from "../../api";
import type { Snippet, SnippetInput } from "./snippetModel";

const path = (orbitId: string, id?: string, tail = "") => `/api/v1/orbits/${orbitId}/snippets${id ? `/${id}` : ""}${tail}`;

/** The file a snippet is exported to and imported from. */
export type SnippetFile = {
  mercury_snippet: number;
  name: string;
  description: string;
  icon?: string;
  nodes: FlowNode[];
  edges: FlowEdge[];
  inputs?: SnippetInput[];
};

export const snippetApi = {
  list: (orbitId: string) => request<{ data: Snippet[] }>("GET", path(orbitId)).then((r) => r.data),
  create: (orbitId: string, b: { name: string; description: string; icon?: string; nodes: FlowNode[]; edges: FlowEdge[]; inputs?: SnippetInput[] }) =>
    request<Snippet>("POST", path(orbitId), b),
  update: (orbitId: string, id: string, b: { name?: string; description?: string; icon?: string }) => request<Snippet>("PATCH", path(orbitId, id), b),
  remove: (orbitId: string, id: string) => request<void>("DELETE", path(orbitId, id)),
  duplicate: (orbitId: string, id: string) => request<Snippet>("POST", path(orbitId, id, "/duplicate")),
  export: (orbitId: string, id: string) => request<SnippetFile>("GET", path(orbitId, id, "/export")),
  import: (orbitId: string, file: unknown) => request<Snippet>("POST", path(orbitId, undefined, "/import"), file),
};

/** Saves a snippet's file to the person's computer. */
export function downloadSnippet(file: SnippetFile) {
  const blob = new Blob([JSON.stringify(file, null, 2)], { type: "application/json" });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = `${file.name.replace(/[\\/:*?"<>|]+/g, "_").trim() || "snippet"}.snippet.json`;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}
