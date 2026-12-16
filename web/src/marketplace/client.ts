import { request } from "../api";

export type Text = { ru: string; en: string };
export type EntryKind = "plugin" | "mcp" | "openapi" | "template" | "bundle";
export type Origin = "builtin" | "remote" | "orbit" | "instance";

export type ConfigHint = { key: string; label?: string; secret?: boolean; required?: boolean };

export type EntrySource = {
  url?: string;
  sha256?: string;
  size?: number;
  transport?: string;
  auth?: string;
  spec_url?: string;
  command?: string;
  args?: string[];
  env?: string[];
  items?: string[];
  tools?: { name: string; description?: string }[];
  hosts?: string[];
  config?: ConfigHint[];
  needs?: string[];
};

export type Installed = {
  entry_id: string;
  version: string;
  ref_kind: "connector" | "app" | "bundle";
  ref_id?: string;
  ref_name?: string;
  installed_at: string;
  updated_at: string;
  update_available: boolean;
};

export type Entry = {
  id: string;
  kind: EntryKind;
  name: Text;
  description: Text;
  author: string;
  version: string;
  tags: string[];
  icon?: string;
  source: EntrySource;
  origin: Origin;
  index?: string;
  mine?: boolean;
  installed: Installed | null;
};

export type SourceStatus = { origin: Origin; name: string; host?: string; count: number; rejected: number; error?: "unavailable" | "invalid" };

export type Catalog = {
  data: Entry[];
  tags: { tag: string; count: number }[];
  kinds: Partial<Record<EntryKind, number>>;
  sources: SourceStatus[];
  plugins_enabled: boolean;
  connectors: boolean;
};

/** Something the person must give before an entry can be installed. */
export type InputField = { kind: "secret" | "username" | "env"; name: string; label?: string; secret?: boolean; required: boolean };

export type Draft = {
  kind: string;
  name: string;
  description: string;
  config: { url?: string; spec_url?: string; auth?: string; auth_name?: string; command?: string };
  fields: InputField[];
};

export type BundleItem = { id: string; kind?: EntryKind; name?: Text; installed: boolean; missing?: boolean };

export type EntryDetail = { entry: Entry; draft: Draft | null; items?: BundleItem[] };

export type InstallBody = {
  lang: string;
  name?: string;
  secret?: string;
  username?: string;
  env?: Record<string, string>;
  update?: boolean;
};

export type InstallResult = {
  entry: string;
  status: "installed" | "updated" | "partial";
  connector?: { id: string; name: string; config: { auth: string }; oauth?: { needs_sign_in?: boolean } };
  items?: { id: string; kind?: EntryKind; status: "installed" | "already" | "needs_input" | "failed"; error?: string }[];
};

export type Publication = {
  index: unknown;
  file_name: string;
  file: string;
};

export const marketApi = {
  list: (orbitId: string, q: { kind?: string; tag?: string; q?: string; lang: string }) => {
    const p = new URLSearchParams({ lang: q.lang });
    if (q.kind) p.set("kind", q.kind);
    if (q.tag) p.set("tag", q.tag);
    if (q.q?.trim()) p.set("q", q.q.trim());
    return request<Catalog>("GET", `/api/v1/orbits/${orbitId}/marketplace?${p}`);
  },
  get: (orbitId: string, id: string, lang: string) =>
    request<EntryDetail>("GET", `/api/v1/orbits/${orbitId}/marketplace/${encodeURIComponent(id)}?lang=${lang}`),
  install: (orbitId: string, id: string, body: InstallBody) =>
    request<InstallResult>("POST", `/api/v1/orbits/${orbitId}/marketplace/${encodeURIComponent(id)}/install`, body),
  exportPublication: (orbitId: string, id: string) =>
    request<Publication>("GET", `/api/v1/orbits/${orbitId}/marketplace/publications/${encodeURIComponent(id)}/export`),
  oauthStart: (orbitId: string, connectorId: string) =>
    request<{ url: string }>("POST", `/api/v1/orbits/${orbitId}/connectors/${connectorId}/oauth/start`, {}),
};
