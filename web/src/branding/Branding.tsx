import { useCallback, useEffect, useRef, useState, type CSSProperties, type FormEvent } from "react";
import { ApiError, type Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { brandVars, logoProblem, normalizeHex } from "./brandModel";
import { brandingApi, type Brand } from "./brandingApi";
import { useBrandingText, type BrandingText } from "./brandingStrings";
import "./branding.css";

/**
 * "Оформление" / "Branding": the orbit's logo, name, accent colour and the
 * switch that hides the Mercury label, with a live preview of a public page
 * header. For the workspace settings dialog; everyone in the orbit sees it,
 * only owners and admins can change it.
 *
 * Props: orbit (the current orbit; its role decides whether the form is editable).
 */
export function Branding({ orbit }: { orbit: Orbit }) {
  const { t } = useI18n();
  const s = useBrandingText();
  const canEdit = orbit.role === "owner" || orbit.role === "admin";
  const [brand, setBrand] = useState<Brand | null>(null);
  const [form, setForm] = useState({ name: "", accent_hex: "", hide_label: false });
  const [error, setError] = useState<string | null>(null);
  const [saved, setSaved] = useState(false);
  const [busy, setBusy] = useState(false);
  const fileInput = useRef<HTMLInputElement>(null);

  const adopt = useCallback((b: Brand) => {
    setBrand(b);
    setForm({ name: b.name, accent_hex: b.accent_hex, hide_label: b.hide_label });
  }, []);

  useEffect(() => {
    setBrand(null);
    setError(null);
    let live = true;
    brandingApi.get(orbit.id).then(
      (b) => live && adopt(b),
      (e) => live && setError(errorText(t, e)),
    );
    return () => {
      live = false;
    };
  }, [orbit.id, adopt, t]);

  const hex = form.accent_hex.trim() === "" ? "" : normalizeHex(form.accent_hex);
  const hexBad = hex === null;
  const dirty = !!brand && (form.name.trim() !== brand.name || (hex ?? form.accent_hex) !== brand.accent_hex || form.hide_label !== brand.hide_label);
  const edit = (patch: Partial<typeof form>) => {
    setSaved(false);
    setForm((f) => ({ ...f, ...patch }));
  };

  async function save(e: FormEvent) {
    e.preventDefault();
    if (!brand || hexBad || busy) return;
    setBusy(true);
    setError(null);
    setSaved(false);
    try {
      adopt(await brandingApi.save(orbit.id, { name: form.name.trim(), accent_hex: hex ?? "", hide_label: form.hide_label }));
      setSaved(true);
    } catch (err) {
      setError(brandingError(s, t, err));
    } finally {
      setBusy(false);
    }
  }

  async function pick(file: File | undefined) {
    if (!file || !brand) return;
    const problem = logoProblem(file);
    if (problem) {
      setError(s.problems[problem]);
      return;
    }
    setBusy(true);
    setError(null);
    setSaved(false);
    try {
      // The upload changes only the logo: keep what is being typed in the form.
      const b = await brandingApi.uploadLogo(orbit.id, file);
      setBrand(b);
    } catch (err) {
      setError(brandingError(s, t, err));
    } finally {
      setBusy(false);
      if (fileInput.current) fileInput.current.value = "";
    }
  }

  async function removeLogo() {
    if (!window.confirm(s.removeConfirm)) return;
    setBusy(true);
    setError(null);
    try {
      setBrand(await brandingApi.removeLogo(orbit.id));
    } catch (err) {
      setError(brandingError(s, t, err));
    } finally {
      setBusy(false);
    }
  }

  if (!brand) {
    return (
      <section className="brand-section" aria-labelledby="brand-title">
        <h3 id="brand-title">{s.title}</h3>
        {error ? (
          <p className="form-error" role="alert">
            {error}
          </p>
        ) : (
          <p className="muted">{s.loading}</p>
        )}
      </section>
    );
  }

  const planBlocks = !brand.can_hide_label && !form.hide_label;
  const previewName = form.name.trim();

  return (
    <section className="brand-section" aria-labelledby="brand-title">
      <div>
        <h3 id="brand-title">{s.title}</h3>
        <p className="muted">{s.lead}</p>
      </div>
      {!canEdit && <p className="access-note">{s.adminOnly}</p>}

      <Preview s={s} name={previewName} logo={brand.logo_url} accent={hexBad ? "" : (hex ?? "")} hideLabel={form.hide_label} />

      <form className="brand-form" onSubmit={save}>
        <fieldset disabled={!canEdit || busy}>
          <div className="field">
            <span className="field-label" id="brand-logo-label">
              {s.logo}
            </span>
            <div className="brand-logo-row" role="group" aria-labelledby="brand-logo-label">
              <div className="brand-logo-box">{brand.logo_url ? <img src={brand.logo_url} alt={s.logoAlt} /> : <span>{s.logoNone}</span>}</div>
              {canEdit && (
                <>
                  <input
                    ref={fileInput}
                    id="brand-file"
                    className="brand-file"
                    type="file"
                    accept="image/png,image/jpeg,image/svg+xml,image/webp,.png,.jpg,.jpeg,.svg,.webp"
                    onChange={(e) => void pick(e.target.files?.[0])}
                  />
                  <label htmlFor="brand-file" className="btn btn-quiet">
                    {busy ? s.uploading : brand.has_logo ? s.replace : s.upload}
                  </label>
                  {brand.has_logo && (
                    <button type="button" className="btn-text" onClick={removeLogo}>
                      {s.remove}
                    </button>
                  )}
                </>
              )}
            </div>
            <span className="field-hint">{s.logoHint}</span>
          </div>
        </fieldset>

        <fieldset disabled={!canEdit || busy}>
          <label className="field">
            <span className="field-label">{s.name}</span>
            <input value={form.name} maxLength={60} onChange={(e) => edit({ name: e.target.value })} autoComplete="off" />
            <span className="field-hint">{s.nameHint}</span>
          </label>
        </fieldset>

        <fieldset disabled={!canEdit || busy}>
          <div className="field">
            <label className="field-label" htmlFor="brand-hex">
              {s.accent}
            </label>
            <div className="brand-color-row">
              <input
                type="color"
                aria-label={s.accentPick}
                value={hex || "#e39b2e"}
                onChange={(e) => edit({ accent_hex: e.target.value })}
              />
              <input
                id="brand-hex"
                className="brand-hex"
                value={form.accent_hex}
                placeholder="#1a2b3c"
                maxLength={7}
                spellCheck={false}
                aria-invalid={hexBad || undefined}
                onChange={(e) => edit({ accent_hex: e.target.value })}
              />
              {form.accent_hex !== "" && canEdit && (
                <button type="button" className="btn-text" onClick={() => edit({ accent_hex: "" })}>
                  {s.accentClear}
                </button>
              )}
            </div>
            <span className="field-hint">{s.accentHint}</span>
          </div>
        </fieldset>

        <fieldset disabled={!canEdit || busy || planBlocks}>
          <label className="brand-check">
            <input type="checkbox" checked={form.hide_label} onChange={(e) => edit({ hide_label: e.target.checked })} />
            <span>
              {s.hideLabel}
              <span className="field-hint">{planBlocks ? s.hideLabelPlan : s.hideLabelHint}</span>
            </span>
          </label>
        </fieldset>

        <p className="field-hint">{s.precedence}</p>
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
        {canEdit && (
          <div className="row-actions">
            <button className="btn btn-primary" type="submit" disabled={busy || !dirty || hexBad}>
              {s.save}
            </button>
            {saved && (
              <span className="brand-ok" role="status">
                {s.saved}
              </span>
            )}
          </div>
        )}
      </form>
    </section>
  );
}

/** What the server refused, in the console language: the brand fields have their own reasons. */
function brandingError(s: BrandingText, t: Parameters<typeof errorText>[0], err: unknown): string {
  if (err instanceof ApiError && err.code === "validation" && err.reason && s.serverReasons[err.reason]) return s.serverReasons[err.reason];
  return errorText(t, err);
}

function Preview(props: { s: BrandingText; name: string; logo?: string; accent: string; hideLabel: boolean }) {
  const { s, name, logo, accent, hideLabel } = props;
  const { t } = useI18n();
  const style = brandVars({ accent_hex: accent }) as CSSProperties;
  return (
    <div className="brand-preview" style={style} role="img" aria-label={s.previewTitle}>
      <p className="brand-preview-cap" aria-hidden="true">
        {s.previewTitle}
      </p>
      <div className="brand-preview-page" aria-hidden="true">
        <div className="brand-preview-head">
          {logo ? <img className="brand-preview-logo" src={logo} alt="" /> : <span className="brand-preview-mark">{(name || "M").slice(0, 1).toUpperCase()}</span>}
          <div className="brand-preview-names">
            {name && <p className="brand-preview-brand">{name}</p>}
            <p className="brand-preview-title">{s.previewSample}</p>
          </div>
        </div>
        <div className="brand-preview-bubble">{s.previewHello}</div>
        <button type="button" className="brand-preview-send" tabIndex={-1}>
          {s.previewSend}
        </button>
        {!hideLabel && <p className="brand-preview-foot">{t.poweredBy}</p>}
      </div>
    </div>
  );
}
