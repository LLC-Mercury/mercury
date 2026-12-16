import { request } from "../api";

export type Text = { ru: string; en: string };
export type TemplateKind = "assistant" | "flow" | "chat_flow";

/** One card of the gallery. */
export type TemplateCard = {
  id: string;
  source: "builtin" | "remote";
  kind: TemplateKind;
  category: string;
  title: Text;
  description: Text;
  /** Labels in both languages; a tag with no text in the UI language is left out. */
  tags: Text[];
  needs: string[];
  setup?: { code: string; text: Text }[];
  library?: { name: Text; mode: string };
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
  lang: string;
};

export type UseResult = {
  kind: TemplateKind;
  id: string;
  name: string;
  library_id?: string;
  setup: { code: string; message: string }[];
};

export const templatesApi = {
  list: () => request<TemplateList>("GET", "/api/v1/templates"),
  get: (id: string, lang: string) => request<TemplateDetail>("GET", `/api/v1/templates/${encodeURIComponent(id)}?lang=${lang}`),
  use: (orbitId: string, id: string, body: UseBody) =>
    request<UseResult>("POST", `/api/v1/orbits/${orbitId}/templates/${encodeURIComponent(id)}/use`, body),
};
