import { request } from "../api";

// API calls of plugin permissions, debugging and endpoints.

export type InstallPolicy = "owners" | "admins" | "editors";
export type DebugPolicy = "admins" | "off";
export type PluginSettings = { install_policy: InstallPolicy; debug_policy: DebugPolicy };

export type DebugKey = {
  id: string;
  name: string;
  /** The last characters of the key, to tell keys apart. */
  hint: string;
  created_by: string;
  created_at: string;
  expires_at: string;
  last_used_at?: string;
};
export type DebugPlugin = {
  connector_id: string;
  name: string;
  key_id: string;
  key_name: string;
  sha256: string;
  size: number;
  tools: string[];
  updated_at: string;
  expires_at: string;
};
export type DebugState = {
  settings: PluginSettings;
  keys: DebugKey[];
  plugins: DebugPlugin[];
  limits: { keys: number; max_hours: number };
};
export type DebugCall = {
  id: string;
  tool: string;
  input: string;
  output: string;
  error?: string;
  logs?: string;
  is_error: boolean;
  duration_ms: number;
  created_at: string;
};

export type EndpointItem = {
  /** Set once the endpoint was enabled at least once. */
  id?: string;
  connector_id: string;
  connector_name: string;
  name: string;
  method: string;
  description?: string;
  enabled: boolean;
  /** The full address, for enabled and disabled-but-issued endpoints. */
  url?: string;
  created_at?: string;
  rotated_at?: string;
};
export type EndpointCall = {
  id: string;
  method: string;
  status: number;
  duration_ms: number;
  size: number;
  error?: string;
  created_at: string;
};
export type EndpointList = { data: EndpointItem[]; limits: { body_bytes: number; rate_per_minute: number } };

const o = (orbitId: string) => `/api/v1/orbits/${orbitId}`;

export const pluginsApi = {
  settings: (orbitId: string) => request<PluginSettings>("GET", `${o(orbitId)}/plugin-settings`),
  saveSettings: (orbitId: string, body: PluginSettings) => request<PluginSettings>("PUT", `${o(orbitId)}/plugin-settings`, body),

  debug: (orbitId: string) => request<DebugState>("GET", `${o(orbitId)}/plugins/debug`),
  createKey: (orbitId: string, name: string, hours: number) =>
    request<{ key: DebugKey; secret: string }>("POST", `${o(orbitId)}/plugins/debug/keys`, { name, hours }),
  revokeKey: (orbitId: string, keyId: string) => request<void>("DELETE", `${o(orbitId)}/plugins/debug/keys/${keyId}`),
  debugCalls: (orbitId: string, connectorId: string) =>
    request<{ data: DebugCall[]; log_capture: boolean }>("GET", `${o(orbitId)}/plugins/debug/plugins/${connectorId}/calls`),

  endpoints: (orbitId: string) => request<EndpointList>("GET", `${o(orbitId)}/plugins/endpoints`),
  endpointAction: (orbitId: string, connectorId: string, name: string, action: "enable" | "disable" | "rotate") =>
    request<EndpointItem>("POST", `${o(orbitId)}/plugins/endpoints/${connectorId}/${name}/${action}`),
  endpointCalls: (orbitId: string, endpointId: string, limit = 20) =>
    request<{ data: EndpointCall[] }>("GET", `${o(orbitId)}/plugins/endpoints/calls?endpoint=${endpointId}&limit=${limit}`),
};
