import { request } from "../api";
import type { Checklist, ChecklistState } from "./checklistModel";

const o = (orbitId: string) => `/api/v1/orbits/${orbitId}/onboarding`;

export const onboardingApi = {
  get: (orbitId: string) => request<Checklist>("GET", o(orbitId)),
  /** state: "" shows the card, "collapsed" folds it, "dismissed" hides it for this person in this orbit. */
  set: (orbitId: string, state: ChecklistState) => request<Checklist>("PUT", o(orbitId), { state }),
};
