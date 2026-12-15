import { AnimatePresence, m } from "motion/react";
import { useEffect, useState, type FormEvent } from "react";
import {
  api,
  type Model,
  type Orbit,
  type Provider,
  type ProviderInfo,
} from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { ConnectForm } from "./Providers";

// Cheap, quick models make a good first choice; the list is checked in order.
const preferred = [
  /gemini-[\d.]+-flash(?!-lite)/,
  /flash/,
  /mini/,
  /yandexgpt-5\.1/,
  /gigachat-2(?!-max)/i,
  /haiku/,
  /lite/,
  /deepseek-chat/,
];

function suggest(models: Model[]): string {
  for (const re of preferred) {
    const hit = models.find((x) => re.test(x.id));
    if (hit) return hit.id;
  }
  return models[0]?.id ?? "";
}

/**
 * The orbit has no provider yet: one key, one model, and an assistant that
 * can answer straight away. Two real steps, so they are numbered.
 */
export function FirstRun(props: {
  orbit: Orbit;
  onConnected: () => void;
  onDone: (assistantId: string) => void;
}) {
  const { orbit, onConnected, onDone } = props;
  const { t } = useI18n();
  const [catalog, setCatalog] = useState<ProviderInfo[]>([]);
  const [connected, setConnected] = useState<{
    provider: Provider;
    models: Model[];
  } | null>(null);
  const [model, setModel] = useState("");
  const [name, setName] = useState<string>(t.firstAssistantDefault);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    api.providerCatalog().then(setCatalog, () => setCatalog([]));
  }, []);

  async function create(e: FormEvent) {
    e.preventDefault();
    if (!connected) return;
    setBusy(true);
    setError(null);
    try {
      const settings = await api.settings(orbit.id);
      await api.setSettings(orbit.id, {
        ...settings,
        default_credential_id: connected.provider.id,
        default_model: model,
      });
      const a = await api.createAssistant(orbit.id, name);
      onDone(a.id);
    } catch (err) {
      setError(errorText(t, err));
      setBusy(false);
    }
  }

  const step = connected ? 2 : 1;
  return (
    <section className="first-run" aria-labelledby="first-run-title">
      <h2 id="first-run-title">{t.firstRunTitle}</h2>
      <p className="muted">{t.firstRunLead}</p>
      <ol className="first-run-steps">
        {[t.stepKey, t.stepModel].map((label, i) => (
          <li
            key={label}
            className={
              step === i + 1 ? "is-current" : step > i + 1 ? "is-done" : ""
            }
          >
            <span className="first-run-dot" aria-hidden="true">
              {i + 1}
            </span>
            {label}
          </li>
        ))}
      </ol>
      <AnimatePresence mode="wait" initial={false}>
        {!connected ? (
          <m.div
            key="key"
            initial={{ opacity: 0, x: -12 }}
            animate={{ opacity: 1, x: 0 }}
            exit={{ opacity: 0, x: -12 }}
          >
            {catalog.length > 0 && (
              <ConnectForm
                orbitId={orbit.id}
                catalog={catalog}
                localOnly={false}
                title={t.stepKey}
                onConnected={(res) => {
                  setConnected(res);
                  setModel(suggest(res.models));
                  onConnected();
                }}
              />
            )}
          </m.div>
        ) : (
          <m.form
            key="model"
            className="connect-form"
            onSubmit={create}
            initial={{ opacity: 0, x: 12 }}
            animate={{ opacity: 1, x: 0 }}
            noValidate
          >
            <h3>{t.stepModel}</h3>
            <p className="form-ok" role="status">
              {t.keyWorks(connected.models.length)}
            </p>
            <label className="field">
              <span className="field-label">{t.model}</span>
              <select value={model} onChange={(e) => setModel(e.target.value)}>
                {connected.models.map((x) => (
                  <option key={x.id} value={x.id}>
                    {x.name && x.name !== x.id ? `${x.name} (${x.id})` : x.id}
                  </option>
                ))}
              </select>
              <span className="field-hint">{t.defaultModelHint}</span>
            </label>
            <label className="field">
              <span className="field-label">{t.firstAssistantName}</span>
              <input
                value={name}
                maxLength={80}
                required
                onChange={(e) => setName(e.target.value)}
              />
            </label>
            {error && (
              <p className="form-error" role="alert">
                {error}
              </p>
            )}
            <div className="row-actions">
              <button
                className="btn btn-primary"
                type="submit"
                disabled={busy || !model || !name.trim()}
              >
                {t.createAndOpen}
              </button>
            </div>
          </m.form>
        )}
      </AnimatePresence>
    </section>
  );
}
