import { useI18n } from "../i18n";
import type { PublicBrand } from "./brandModel";

/**
 * The orbit's logo and name for the top of a public page (app page, wait page).
 * Renders nothing when there is neither. Not used when the app has its own icon:
 * the server leaves logo_url out then.
 */
export function BrandMark({ brand, className }: { brand?: PublicBrand; className?: string }) {
  if (!brand?.logo_url) return null;
  return <img className={className ?? "public-logo"} src={brand.logo_url} alt={brand.name ?? ""} />;
}

/** The small "Powered by Mercury" line, unless the brand hides it. */
export function PoweredBy({ show, className }: { show: boolean; className?: string }) {
  const { t } = useI18n();
  return show ? <p className={className ?? "public-foot"}>{t.poweredBy}</p> : null;
}
