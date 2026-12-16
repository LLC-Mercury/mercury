import { request } from "../api";

export type RuntimeState = "not_installed" | "installing" | "ready" | "failed";

export type PyRuntime = {
  state: RuntimeState;
  percent: number;
  step?: string;
  error?: string;
  supported: boolean;
  offline: boolean;
  python?: string;
  release: string;
  platform: string;
  env: boolean;
  packages: number;
};

export type PyPool = {
  warm: number;
  warm_want: number;
  starting: number;
  running: number;
  queued: number;
  max_runs: number;
  memory_mb: number;
  network: boolean;
  runs: number;
  failed: number;
  timed_out: number;
  busy: number;
  started: number;
  last_run_ms: number;
};

export type PyStatus = {
  /** "managed" is the built-in Python; "sidecar" means a sidecar runs the step and the built-in one is not used. */
  backend: "managed" | "sidecar";
  runtime: PyRuntime;
  pool: PyPool;
};

export type PyPackage = {
  name: string;
  spec: string;
  installed?: string;
  added_by?: string;
  created_at: string;
};

export type JobState = "queued" | "running" | "done" | "failed";

export type PyJob = {
  id: string;
  op: "install" | "remove" | "rebuild";
  spec: string;
  state: JobState;
  error?: string;
  started_at: string;
  ended_at?: string;
  /** Only in the answer for one job. */
  log?: string;
};

const base = "/api/v1/operator/python";

export const pythonApi = {
  status: () => request<PyStatus>("GET", base),
  install: () => request<{ runtime: PyRuntime }>("POST", `${base}/install`, {}),
  packages: () => request<{ data: PyPackage[] }>("GET", `${base}/packages`),
  addPackage: (spec: string) => request<{ job: PyJob }>("POST", `${base}/packages`, { spec }),
  removePackage: (name: string) => request<{ job: PyJob }>("DELETE", `${base}/packages/${encodeURIComponent(name)}`),
  rebuild: () => request<{ job: PyJob }>("POST", `${base}/packages/rebuild`, {}),
  jobs: () => request<{ data: PyJob[] }>("GET", `${base}/jobs`),
  job: (id: string) => request<PyJob>("GET", `${base}/jobs/${encodeURIComponent(id)}`),
};
