import { useEffect, useState } from "react";
import { api, type Model, type Provider } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";

/** Provider and model selects; the model list loads from the provider. */
export function ModelPicker(props: {
  orbitId: string;
  providers: Provider[];
  credentialId: string;
  model: string;
  onChange: (credentialId: string, model: string) => void;
}) {
  const { orbitId, providers, credentialId, model, onChange } = props;
  const { t } = useI18n();
  const [models, setModels] = useState<Model[] | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    setModels(null);
    setError(null);
    if (!credentialId) return;
    let live = true;
    api.models(orbitId, credentialId).then(
      (list) => live && setModels(list),
      (e) => live && setError(errorText(t, e)),
    );
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbitId, credentialId]);

  const options = models ? [...models] : [];
  if (model && !options.some((m) => m.id === model))
    options.unshift({ id: model });

  return (
    <div className="field-pair">
      <label className="field">
        <span className="field-label">{t.provider}</span>
        <select
          value={credentialId}
          onChange={(e) => onChange(e.target.value, "")}
        >
          <option value="">{t.chooseProvider}</option>
          {providers.map((p) => (
            <option key={p.id} value={p.id}>
              {p.name}
            </option>
          ))}
        </select>
      </label>
      <label className="field">
        <span className="field-label">{t.model}</span>
        <select
          value={model}
          disabled={!credentialId || (!models && !error)}
          onChange={(e) => onChange(credentialId, e.target.value)}
        >
          <option value="">
            {credentialId && !models && !error
              ? t.loadingModels
              : t.chooseModel}
          </option>
          {options.map((m) => (
            <option key={m.id} value={m.id}>
              {m.name && m.name !== m.id ? `${m.name} (${m.id})` : m.id}
            </option>
          ))}
        </select>
        {error && <span className="field-hint form-error">{error}</span>}
      </label>
    </div>
  );
}
