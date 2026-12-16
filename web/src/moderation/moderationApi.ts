import { request } from "../api";
import type { ModerationPoint, ModerationProvider } from "./moderationModel";

export type { ModerationPoint, ModerationProvider };

// API calls of content moderation. They live here, not in api.ts, so the
// card is self-contained.

/** What the server keeps for one app. The API key is write-only: has_key tells that one is set. */
export type ModerationSettings = {
  input: boolean;
  output: boolean;
  provider: ModerationProvider;
  keywords: string[];
  credential_id?: string;
  model?: string;
  url?: string;
  api_key?: string;
  has_key?: boolean;
  clear_key?: boolean;
  preset: string;
  fail_closed: boolean;
};

export type ModerationVerdict = { flagged: boolean; reply?: string; reason?: string; error?: string };

const path = (orbitId: string, appId: string) => `/api/v1/orbits/${orbitId}/apps/${appId}/moderation`;

export const moderationApi = {
  get: (orbitId: string, appId: string) => request<ModerationSettings>("GET", path(orbitId, appId)),
  save: (orbitId: string, appId: string, s: ModerationSettings) => request<ModerationSettings>("PUT", path(orbitId, appId), s),
  test: (orbitId: string, appId: string, point: ModerationPoint, text: string) =>
    request<ModerationVerdict>("POST", `${path(orbitId, appId)}/test`, { point, text }),
};
