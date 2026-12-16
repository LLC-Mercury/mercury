import { apiUpload, request } from "../api";
import type { PublicBrand } from "./brandModel";

/** The orbit's brand as the console edits it. */
export type Brand = {
  name: string;
  accent_hex: string;
  hide_label: boolean;
  has_logo: boolean;
  logo_mime?: string;
  logo_size?: number;
  logo_sha?: string;
  logo_url?: string;
  updated_at: string;
  /** False when the orbit's plan does not include hiding the Mercury label. */
  can_hide_label: boolean;
  max_logo_kb: number;
};

export type BrandInput = { name: string; accent_hex: string; hide_label: boolean };

const o = (orbitId: string) => `/api/v1/orbits/${orbitId}/branding`;

export const brandingApi = {
  get: (orbitId: string) => request<Brand>("GET", o(orbitId)),
  save: (orbitId: string, body: BrandInput) => request<Brand>("PUT", o(orbitId), body),
  uploadLogo: (orbitId: string, file: File) => apiUpload<Brand>(`${o(orbitId)}/logo`, file, () => {}),
  removeLogo: (orbitId: string) => request<Brand>("DELETE", `${o(orbitId)}/logo`),
  /** The public document; the pages get the same data inside their own answers. */
  publicBrand: (orbitId: string) => request<PublicBrand>("GET", `/api/v1/brand/${orbitId}`),
};
