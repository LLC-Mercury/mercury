import { request } from "../api";

/** A plan: limits of 0 mean "no limit"; public_pages is a switch. */
export type Plan = {
  id: string;
  name: string;
  description: string;
  max_members: number;
  max_assistants: number;
  max_storage_mb: number;
  max_documents: number;
  max_spend: number;
  max_runs: number;
  max_api_keys: number;
  public_pages: boolean;
  /** May the orbit hide the "Made with Mercury" label on what it publishes. */
  hide_branding: boolean;
  stripe_price_id: string;
  is_default: boolean;
  orbits?: number;
};

export type PlanInput = Omit<Plan, "id" | "orbits">;

export type PlanUsage = {
  members: number;
  pending_invites: number;
  assistants: number;
  storage_mb: number;
  documents: number;
  spend: number;
  runs: number;
  api_keys: number;
  public_pages: number;
};

export type OrbitPlan = {
  plan: Plan | null;
  own: boolean;
  usage: PlanUsage;
  month: string;
  resets_at: string;
  stripe: boolean;
  can_manage: boolean;
  offers?: Plan[];
};

export type OperatorOrbit = {
  id: string;
  name: string;
  owner: string;
  plan_id: string;
  plan_name: string;
  own_plan: boolean;
  members: number;
  assistants: number;
  storage_mb: number;
  spend: number;
  runs: number;
  stripe: boolean;
  created_at: string;
};

export const billingApi = {
  orbitPlan: (orbitId: string) => request<OrbitPlan>("GET", `/api/v1/orbits/${orbitId}/plan`),
  checkout: (orbitId: string, planId: string) =>
    request<{ url: string }>("POST", `/api/v1/orbits/${orbitId}/billing/checkout`, { plan_id: planId }),
  portal: (orbitId: string) => request<{ url: string }>("POST", `/api/v1/orbits/${orbitId}/billing/portal`, {}),

  plans: () => request<{ data: Plan[]; stripe: boolean }>("GET", "/api/v1/operator/plans"),
  createPlan: (p: PlanInput) => request<Plan>("POST", "/api/v1/operator/plans", p),
  updatePlan: (id: string, p: PlanInput) => request<Plan>("PUT", `/api/v1/operator/plans/${id}`, p),
  deletePlan: (id: string) => request<void>("DELETE", `/api/v1/operator/plans/${id}`),
  orbits: (q: string, offset: number) =>
    request<{ data: OperatorOrbit[]; total: number }>(
      "GET",
      `/api/v1/operator/orbits?q=${encodeURIComponent(q)}&limit=50&offset=${offset}`,
    ),
  setOrbitPlan: (orbitId: string, planId: string) =>
    request<void>("PUT", `/api/v1/operator/orbits/${orbitId}/plan`, { plan_id: planId }),
};
