import { useEffect, useState, type FormEvent } from "react";
import { ApiError } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { templatesApi } from "./client";
import { useTemplateText } from "./strings";

/**
 * Publish an assistant or a flow as a template: for this orbit's members or,
 * for the server's operator, for every orbit. Publishing the same app again
 * updates its template and raises the version.
 */
export function PublishTemplate({
  orbitId,
  appId,
  appName,
  canEdit,
  onPublished,
}: {
  orbitId: string;
  appId: string;
  appName: string;
  canEdit: boolean;
  /** Called after a template was published or updated. */
  onPublished?: () => void;
}) {
  const x = useTemplateText();
  const { t, lang } = useI18n();
  const [open, setOpen] = useState(false);
  const [operator, setOperator] = useState(false);
  const [scope, setScope] = useState<"orbit" | "instance">("orbit");
  const [title, setTitle] = useState(appName);
  const [description, setDescription] = useState("");
  const [tags, setTags] = useState("");
  const [icon, setIcon] = useState("");
  const [category, setCategory] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState<string | null>(null);

  useEffect(() => {
    if (open) templatesApi.operator().then(setOperator, () => setOperator(false));
  }, [open]);

  async function publish(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    setDone(null);
    // The text is written in the language of the page; the other language reads the same.
    const both = (v: string) => ({ ru: v, en: v });
    try {
      const r = await templatesApi.publish(orbitId, appId, {
        scope,
        title: title.trim() ? both(title.trim()) : undefined,
        description: description.trim() ? both(description.trim()) : undefined,
        tags: tags
          .split(",")
          .map((g) => g.trim())
          .filter(Boolean)
          .map(both),
        icon: icon.trim() || undefined,
        category: category || undefined,
      });
      setDone(x.published(r.template.version ?? 1, r.created));
      onPublished?.();
    } catch (err) {
      setError(err instanceof ApiError && err.code === "too_many_templates" ? x.tooMany : errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="access-block">
      <h3>{x.publishTitle}</h3>
      <p className="muted">{x.publishHint}</p>
      {!canEdit ? (
        <p className="muted">{x.publishViewer}</p>
      ) : !open ? (
        <div className="access-actions">
          <button className="btn btn-quiet" onClick={() => setOpen(true)}>
            {x.publishOpen}
          </button>
        </div>
      ) : (
        <form className="tpl-publish" onSubmit={publish}>
          {operator && (
            <fieldset className="tpl-model">
              <legend className="field-label">{x.scope}</legend>
              {(["orbit", "instance"] as const).map((s) => (
                <label key={s} className="check">
                  <input type="radio" name="tpl-scope" checked={scope === s} onChange={() => setScope(s)} />
                  {s === "orbit" ? x.scopeOrbit : x.scopeInstance}
                </label>
              ))}
            </fieldset>
          )}
          <label className="field">
            <span className="field-label">{x.cardTitle}</span>
            <input value={title} maxLength={80} onChange={(e) => setTitle(e.target.value)} />
          </label>
          <label className="field">
            <span className="field-label">{x.cardDescription}</span>
            <textarea value={description} rows={3} maxLength={400} onChange={(e) => setDescription(e.target.value)} />
          </label>
          <label className="field">
            <span className="field-label">{x.cardTags}</span>
            <input value={tags} onChange={(e) => setTags(e.target.value)} />
          </label>
          <div className="var-card-grid">
            <label className="field">
              <span className="field-label">{x.cardIcon}</span>
              <input value={icon} maxLength={8} onChange={(e) => setIcon(e.target.value)} />
            </label>
            <label className="field">
              <span className="field-label">{x.cardCategory}</span>
              <select value={category} onChange={(e) => setCategory(e.target.value)}>
                <option value="" />
                {Object.entries(x.categories).map(([k, label]) => (
                  <option key={k} value={k}>
                    {label}
                  </option>
                ))}
              </select>
            </label>
          </div>
          <div className="access-actions">
            <button className="btn btn-primary" type="submit" disabled={busy}>
              {busy ? x.publishing : x.publish}
            </button>
            <button className="btn btn-quiet" type="button" onClick={() => setOpen(false)}>
              {x.cancel}
            </button>
          </div>
          {done && (
            <p className="muted" role="status" lang={lang}>
              {done}
            </p>
          )}
          {error && (
            <p className="form-error" role="alert">
              {error}
            </p>
          )}
        </form>
      )}
    </section>
  );
}
