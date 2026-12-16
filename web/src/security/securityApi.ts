import { request } from "../api";

// API calls of the two security features: IP policies and the file scan.
// They live here, not in api.ts, so the pages are self-contained.

export type AccessPoint = "web" | "api" | "mcp" | "webhook" | "knowledge";
export const ACCESS_POINTS: AccessPoint[] = ["web", "api", "mcp", "webhook"];

export type IpEntry = { cidr: string; note?: string };
export type IpUse = { app_id: string; app_name: string; app_kind: "assistant" | "flow" | "knowledge_key"; access_point: AccessPoint };
export type IpPolicy = {
  id: string;
  name: string;
  note?: string;
  entries: IpEntry[];
  used_by: IpUse[];
  created_at: string;
  updated_at: string;
};
export type IpPolicyInput = { name: string; note: string; entries: IpEntry[] };
export type IpPolicyList = { data: IpPolicy[]; my_ip: string; limits: { policies: number; entries: number; per_access_point: number } };
export type AppIpState = {
  kind: "assistant" | "flow" | "knowledge_key";
  /** Access points this app has (a webhook only on flows). */
  points: AccessPoint[];
  /** Policy IDs on each access point; an empty list means open to everyone. */
  policies: Partial<Record<AccessPoint, string[]>>;
  my_ip: string;
  /** Whether the caller's own address passes each access point. */
  allows_me: Partial<Record<AccessPoint, boolean>>;
};
export type MyIp = { ip: string; trust_proxy: boolean; forwarded_for?: string; remote_addr?: string };

export type FileScanSettings = { block_macros: boolean; clamav: boolean; fail_mode: "open" | "closed" };
export type ClamStatus = { state: "connected" | "not_configured" | "error"; version?: string; error?: string };
export type BlockedFile = {
  id: string;
  file_name: string;
  size: number;
  rule: string;
  reason: string;
  source: string;
  actor_id?: string;
  actor_name?: string;
  created_at: string;
};
export type FileScanState = { settings: FileScanSettings; clamav: ClamStatus; blocked: BlockedFile[]; max_upload_mb: number };

const o = (orbitId: string) => `/api/v1/orbits/${orbitId}`;

export const securityApi = {
  myIp: () => request<MyIp>("GET", "/api/v1/me/ip"),
  listIpPolicies: (orbitId: string) => request<IpPolicyList>("GET", `${o(orbitId)}/ip-policies`),
  createIpPolicy: (orbitId: string, body: IpPolicyInput) => request<IpPolicy>("POST", `${o(orbitId)}/ip-policies`, body),
  updateIpPolicy: (orbitId: string, id: string, body: IpPolicyInput) => request<IpPolicy>("PUT", `${o(orbitId)}/ip-policies/${id}`, body),
  deleteIpPolicy: (orbitId: string, id: string) => request<void>("DELETE", `${o(orbitId)}/ip-policies/${id}`),
  appIpState: (orbitId: string, appId: string) => request<AppIpState>("GET", `${o(orbitId)}/apps/${appId}/ip-policies`),
  setAppIpPolicies: (orbitId: string, appId: string, point: AccessPoint, policyIds: string[]) =>
    request<AppIpState>("PUT", `${o(orbitId)}/apps/${appId}/ip-policies/${point}`, { policy_ids: policyIds }),
  checkAppIpPolicies: (orbitId: string, appId: string, point: AccessPoint, policyIds: string[]) =>
    request<{ ip: string; allowed: boolean }>("POST", `${o(orbitId)}/apps/${appId}/ip-policies/${point}/check`, { policy_ids: policyIds }),

  fileScan: (orbitId: string) => request<FileScanState>("GET", `${o(orbitId)}/file-scan`),
  saveFileScan: (orbitId: string, body: FileScanSettings) => request<{ settings: FileScanSettings }>("PUT", `${o(orbitId)}/file-scan`, body),
  blockedFiles: (orbitId: string, limit = 50) => request<{ data: BlockedFile[] }>("GET", `${o(orbitId)}/file-scan/blocked?limit=${limit}`),
};
