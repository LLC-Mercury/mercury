import { api, apiCall, apiUpload, type Assistant, type AssistantConfig, type AgentConfig, type ToolRef } from "../api";

/** How the agent's tool loop talks to the model (see GET /api/v1/agent-strategies). */
export type StrategyInfo = {
  id: string;
  name: { ru: string; en: string };
  description: { ru: string; en: string };
  native_tools: boolean;
  builtin: boolean;
};

export type AgentProfile = { role?: string; description?: string; icon?: string };
export type AgentSetup = AgentConfig & { strategy?: string; skills?: string[] };
export type AgentConfigFull = Omit<AssistantConfig, "agent"> & {
  kind?: "agent";
  profile?: AgentProfile;
  agent?: AgentSetup;
};
/** An assistant of kind "agent". */
export type AgentApp = Omit<Assistant, "config"> & { config: AgentConfigFull; created_by?: string };

export type SkillFile = { path: string; content: string };
export type SkillInput = { name: string; description: string; body: string; files: SkillFile[] };
export type Skill = SkillInput & { id: string; orbit_id: string; created_by?: string; created_at: string; updated_at: string };
export type AgentFile = { id: string; name: string; size: number; chars: number; created_at: string };

export type BuildOption = { id: string; name: string; description?: string; tools?: string[] };
export type BuildMessage = { role: "user" | "assistant"; content: string };
export type Proposal = {
  name?: string;
  role?: string;
  description?: string;
  icon?: string;
  prompt?: string;
  greeting?: string;
  strategy?: string;
  max_steps?: number;
  skills?: string[];
  connectors?: string[];
  libraries?: string[];
};
export type BuildResult = { reply: string; proposal?: Proposal; cost: number | null };

const o = (orbitId: string) => `/api/v1/orbits/${orbitId}`;

export const agentsApi = {
  strategies: () => apiCall<{ data: StrategyInfo[] }>("GET", "/api/v1/agent-strategies").then((r) => r.data),
  list: (orbitId: string) => apiCall<{ data: AgentApp[] }>("GET", `${o(orbitId)}/agents`).then((r) => r.data),
  create: (orbitId: string, b: { name: string; role: string; description: string; icon: string }) =>
    apiCall<AgentApp>("POST", `${o(orbitId)}/agents`, b),
  get: (orbitId: string, id: string) => api.assistant(orbitId, id) as Promise<unknown> as Promise<AgentApp>,
  update: (orbitId: string, id: string, name: string, config: AgentConfigFull) =>
    api.updateAssistant(orbitId, id, name, config as unknown as AssistantConfig) as Promise<unknown> as Promise<AgentApp>,

  skills: (orbitId: string) => apiCall<{ data: Skill[] }>("GET", `${o(orbitId)}/skills`).then((r) => r.data),
  createSkill: (orbitId: string, b: SkillInput) => apiCall<Skill>("POST", `${o(orbitId)}/skills`, b),
  updateSkill: (orbitId: string, id: string, b: SkillInput) => apiCall<Skill>("PUT", `${o(orbitId)}/skills/${id}`, b),
  deleteSkill: (orbitId: string, id: string) => apiCall<void>("DELETE", `${o(orbitId)}/skills/${id}`),
  uploadSkill: (orbitId: string, file: File) =>
    apiUpload<{ skill: Skill; skipped: string[] }>(`${o(orbitId)}/skills/upload`, file, () => {}),

  files: (orbitId: string, id: string) => apiCall<{ data: AgentFile[] }>("GET", `${o(orbitId)}/assistants/${id}/files`).then((r) => r.data),
  uploadFile: (orbitId: string, id: string, file: File) => apiUpload<AgentFile>(`${o(orbitId)}/assistants/${id}/files`, file, () => {}),
  deleteFile: (orbitId: string, id: string, fileId: string) => apiCall<void>("DELETE", `${o(orbitId)}/assistants/${id}/files/${fileId}`),

  build: (orbitId: string, id: string, b: { messages: BuildMessage[]; connectors: BuildOption[]; libraries: BuildOption[] }) =>
    apiCall<BuildResult>("POST", `${o(orbitId)}/assistants/${id}/build`, b),
};

export const agentPath = (orbitId: string, id?: string, view?: string) =>
  `/o/${orbitId}/agents${id ? `/${id}${view ? `/${view}` : ""}` : ""}`;

export type { ToolRef };
