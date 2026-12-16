import { request } from "../api";
import type { VarSpec } from "../components/VarForm";

export type Text = { ru: string; en: string };
export type TemplateKind = "assistant" | "flow" | "chat_flow";

/** One card of the gallery. */
export type TemplateCard = {
  id: string;
  source: "builtin" | "remote" | "user";
  /** builtin, remote, orbit (this orbit's own) or instance (published for the whole server). */
  scope: "builtin" | "remote" | "orbit" | "instance";
  kind: TemplateKind;
  category: string;
  title: Text;
  description: Text;
  /** Labels in both languages; a tag with no text in the UI language is left out. */
  tags: Text[];
  needs: string[];
  setup?: { code: string; text: Text }[];
  library?: { name: Text; mode: string };
  /** Questions the template asks when it is used. */
  inputs?: VarSpec[];
  /** Templates people published: */
  icon?: string;
  version?: number;
  author?: { id: string; name: string };
  updated_at?: string;
  mine?: boolean;
  can_delete?: boolean;
};

export type TemplatePreview = {
  steps?: { id: string; type: string; title: string; parent?: string }[];
  inputs?: { name: string; label: string; type: string; required: boolean }[];
  settings?: { prompt?: string; greeting?: string; strict?: boolean; top_k?: number; tools?: string[]; starters?: string[] };
};

export type TemplateDetail = TemplateCard & { preview: TemplatePreview };

export type TemplateList = {
  data: TemplateCard[];
  categories: string[];
  remote: { enabled: boolean; count?: number; skipped?: number; error?: string };
};

export type UseBody = {
  credential_id?: string;
  model?: string;
  embedding_credential_id?: string;
  embedding_model?: string;
  name?: string;
  inputs?: Record<string, string>;
  lang: string;
};

export type PublishBody = {
  scope: "orbit" | "instance";
  title?: Text;
  description?: Text;
  tags?: Text[];
  icon?: string;
  category?: string;
};

export type UseResult = {
  kind: TemplateKind;
  id: string;
  name: string;
  library_id?: string;
  setup: { code: string; message: string }[];
  /** What the import could not match in this orbit (a provider, a knowledge base, a connection). */
  warnings?: { what: string; name: string; matched_name?: string; message?: string }[];
};

export const templatesApi = {
  list: () => request<TemplateList>("GET", "/api/v1/templates"),
  get: (id: string, lang: string) => request<TemplateDetail>("GET", `/api/v1/templates/${encodeURIComponent(id)}?lang=${lang}`),
  /** This orbit's templates and the server's. */
  mine: (orbitId: string) => request<{ data: TemplateCard[] }>("GET", `/api/v1/orbits/${orbitId}/templates`),
  getIn: (orbitId: string, id: string, lang: string) =>
    request<TemplateDetail>("GET", `/api/v1/orbits/${orbitId}/templates/${encodeURIComponent(id)}?lang=${lang}`),
  publish: (orbitId: string, appId: string, body: PublishBody) =>
    request<{ template: TemplateCard; created: boolean }>("POST", `/api/v1/orbits/${orbitId}/apps/${appId}/template`, body),
  remove: (orbitId: string, id: string) => request<void>("DELETE", `/api/v1/orbits/${orbitId}/templates/${encodeURIComponent(id)}`),
  operator: () => request<{ operator?: boolean }>("GET", "/api/v1/me").then((r) => !!r.operator),
  use: (orbitId: string, id: string, body: UseBody) =>
    request<UseResult>("POST", `/api/v1/orbits/${orbitId}/templates/${encodeURIComponent(id)}/use`, body),
};
