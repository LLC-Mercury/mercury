// The pure parts of workspace branding: checks that mirror the server's, and the
// colours a page takes from a brand. No React and no imports of the app, so the
// tests run on their own.

/** How a public page sees the orbit's brand (the server has already applied the app's own settings). */
export type PublicBrand = {
  name?: string;
  /** A same-origin address of the logo, or absent. */
  logo_url?: string;
  /** #rrggbb, or absent when the app chose its own colour or none is set. */
  accent_hex?: string;
  /** True: do not show the "Powered by Mercury" label. */
  hide_label: boolean;
};

export const MAX_LOGO_BYTES = 512 * 1024;
export const LOGO_TYPES = ["image/png", "image/jpeg", "image/svg+xml", "image/webp"] as const;
const LOGO_EXT = [".png", ".jpg", ".jpeg", ".svg", ".webp"];

/** Why a chosen file is not offered to the server, or null when it looks fine. The server decides for real. */
export function logoProblem(f: { name: string; type: string; size: number }): "empty" | "too_large" | "type" | null {
  if (f.size <= 0) return "empty";
  if (f.size > MAX_LOGO_BYTES) return "too_large";
  const okType = (LOGO_TYPES as readonly string[]).includes(f.type);
  const okExt = LOGO_EXT.some((e) => f.name.toLowerCase().endsWith(e));
  return okType || (f.type === "" && okExt) ? null : "type";
}

const HEX6 = /^#[0-9a-f]{6}$/i;

/** Accepts #rgb and #rrggbb (any case) and returns lower case #rrggbb; null for anything else. */
export function normalizeHex(v: string): string | null {
  const s = v.trim().toLowerCase();
  if (/^#[0-9a-f]{3}$/.test(s)) return "#" + [...s.slice(1)].map((c) => c + c).join("");
  return HEX6.test(s) ? s : null;
}

/** Text colour that stays readable on a brand colour (WCAG relative luminance). */
export function inkOn(hex: string): string {
  const h = normalizeHex(hex);
  if (!h) return "#ffffff";
  const ch = (i: number) => {
    const c = parseInt(h.slice(1 + i * 2, 3 + i * 2), 16) / 255;
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  };
  const lum = 0.2126 * ch(0) + 0.7152 * ch(1) + 0.0722 * ch(2);
  // White text needs a luminance of at most about 0.18 for a 4.5:1 ratio; otherwise use dark text.
  return lum > 0.18 ? "#1a1a1a" : "#ffffff";
}

/** CSS custom properties for a page's root element: the brand colour as the accent. Empty when there is none. */
export function brandVars(brand?: Pick<PublicBrand, "accent_hex"> | null): Record<string, string> {
  const hex = brand?.accent_hex ? normalizeHex(brand.accent_hex) : null;
  return hex ? { "--accent": hex, "--accent-ink": inkOn(hex) } : {};
}

/** Whether to show the Mercury label: the server's merged answer wins; an older server falls back to the app's switch. */
export function showLabel(brand: PublicBrand | undefined, siteBranding: boolean): boolean {
  return brand ? !brand.hide_label : siteBranding;
}
