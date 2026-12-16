import { useId } from "react";
import type { Provider, ProviderInfo } from "../api";
import { useI18n } from "../i18n";

export type FallbackValue = { credential_id: string; model: string; compatible: boolean };

export const noFallback: FallbackValue = { credential_id: "", model: "", compatible: false };

const text = {
  ru: {
    title: "Резервный провайдер эмбеддингов",
    hint: "Включается, только когда основной провайдер не отвечает (сбой, таймаут, лимиты). Векторы разных моделей несравнимы, поэтому резерв должен отдавать ту же модель: зеркало с API OpenAI, Azure и OpenAI и т. п.",
    none: "без резерва",
    model: "Модель у резервного провайдера",
    compatible: "Это та же модель, что и основная: векторы совпадают",
    needConfirm: "Отметьте, что модель та же, иначе резерв не сохранится.",
  },
  en: {
    title: "Fallback embedding provider",
    hint: "Used only while the primary provider is down (outage, timeout, rate limits). Vectors of different models cannot be compared, so the fallback must serve the same model: a mirror of the OpenAI API, Azure and OpenAI, and the like.",
    none: "no fallback",
    model: "Model at the fallback provider",
    compatible: "This is the same model as the primary one: the vectors match",
    needConfirm: "Confirm that the model is the same, or the fallback is not saved.",
  },
};

/**
 * EmbeddingFallbackPicker chooses an optional second provider and model that
 * embed when the primary one is down. It asks the person to confirm that both
 * serve the same model; the server also checks the vector sizes.
 */
export function EmbeddingFallbackPicker(props: {
  providers: Provider[];
  catalog: ProviderInfo[];
  primary: { credential_id: string; embedding_model: string };
  value: FallbackValue;
  onChange: (v: FallbackValue) => void;
}) {
  const { providers, catalog, primary, value, onChange } = props;
  const { lang } = useI18n();
  const tx = text[lang === "ru" ? "ru" : "en"];
  const listId = useId();
  const provider = providers.find((p) => p.id === value.credential_id);
  const suggestions = catalog.find((c) => c.kind === provider?.kind)?.embedding_models ?? [];
  if (!primary.credential_id || providers.length === 0) return null;

  return (
    <fieldset className="embedding-picker embedding-fallback">
      <legend className="field-label">{tx.title}</legend>
      <p className="field-hint">{tx.hint}</p>
      <div className="field-pair">
        <label className="field">
          <span className="field-label">{lang === "ru" ? "Провайдер" : "Provider"}</span>
          <select
            value={value.credential_id}
            onChange={(e) => {
              const p = providers.find((x) => x.id === e.target.value);
              const first = catalog.find((c) => c.kind === p?.kind)?.embedding_models?.[0] ?? "";
              onChange(p ? { credential_id: p.id, model: primary.embedding_model || first, compatible: false } : noFallback);
            }}
          >
            <option value="">{tx.none}</option>
            {providers.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name}
              </option>
            ))}
          </select>
        </label>
        {provider && (
          <label className="field">
            <span className="field-label">{tx.model}</span>
            <input
              list={listId}
              value={value.model}
              maxLength={200}
              onChange={(e) => onChange({ ...value, model: e.target.value })}
            />
            <datalist id={listId}>
              {suggestions.map((s) => (
                <option key={s} value={s} />
              ))}
            </datalist>
          </label>
        )}
      </div>
      {provider && (
        <>
          <label className="check">
            <input
              type="checkbox"
              checked={value.compatible}
              onChange={(e) => onChange({ ...value, compatible: e.target.checked })}
            />
            {tx.compatible}
          </label>
          {!value.compatible && <p className="field-hint">{tx.needConfirm}</p>}
        </>
      )}
    </fieldset>
  );
}

/** fallbackOf reads the saved fallback of a library. */
export function fallbackOf(l: { embedding_fallback?: FallbackValue | null }): FallbackValue {
  return l.embedding_fallback ?? noFallback;
}

/** fallbackToSend is what the server gets: a half-filled or unconfirmed fallback is cleared. */
export function fallbackToSend(v: FallbackValue, semantic: boolean): FallbackValue {
  return semantic && v.credential_id && v.model.trim() && v.compatible ? { ...v, model: v.model.trim() } : noFallback;
}
