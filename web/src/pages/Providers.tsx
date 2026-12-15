import { AnimatePresence, m } from "motion/react";
import { useEffect, useState, type FormEvent } from "react";
import {
  api,
  ApiError,
  type Model,
  type Orbit,
  type OrbitSettings,
  type Provider,
  type ProviderInfo,
  type ProviderKind,
} from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { ModelPicker } from "./ModelPicker";

export function Providers({
  orbit,
  providers,
  onChanged,
}: {
  orbit: Orbit;
  providers: Provider[];
  onChanged: () => void;
}) {
  const { t } = useI18n();
  const [catalog, setCatalog] = useState<ProviderInfo[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [settings, setSettings] = useState<OrbitSettings | null>(null);
  const canManage = orbit.role === "owner" || orbit.role === "admin";

  useEffect(() => {
    api.providerCatalog().then(setCatalog, () => setCatalog([]));
  }, []);
  useEffect(() => {
    api.settings(orbit.id).then(setSettings, () => setSettings(null));
  }, [orbit.id]);

  const localOnly = settings?.local_only ?? false;
  const cloudCount = providers.filter((p) => !p.local).length;
  const caps = (k: ProviderKind) =>
    catalog.find((c) => c.kind === k)?.capabilities ?? [];

  async function saveSettings(next: OrbitSettings) {
    setError(null);
    setSettings(next);
    try {
      setSettings(await api.setSettings(orbit.id, next));
    } catch (e) {
      setError(errorText(t, e));
      api.settings(orbit.id).then(setSettings, () => undefined);
    }
  }
  const toggleLocal = () =>
    settings && saveSettings({ ...settings, local_only: !localOnly });

  const nameOf = (k: ProviderKind) =>
    catalog.find((c) => c.kind === k)?.name ?? k;

  return (
    <>
      <p className="lead section-lead">{t.providersLead}</p>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {providers.length === 0 ? (
        <p className="muted empty-line">{t.noProviders}</p>
      ) : (
        <ul className="members">
          <AnimatePresence initial={false}>
            {providers.map((p) => (
              <m.li
                key={p.id}
                layout
                initial={{ opacity: 0 }}
                animate={{ opacity: localOnly && !p.local ? 0.55 : 1 }}
                exit={{ opacity: 0 }}
              >
                <span
                  className={`provider-mark provider-${p.kind}`}
                  aria-hidden="true"
                />
                <span className="member-name provider-line">
                  <span className="provider-title">{p.name}</span>
                  <span className="muted">
                    <span className={`where-tag ${p.local ? "is-local" : ""}`}>
                      {p.local ? t.inYourNetwork : t.inCloud}
                    </span>
                    {p.name !== nameOf(p.kind) && `${nameOf(p.kind)}, `}
                    {p.key_hint
                      ? `${t.keyEnding}${p.key_hint}`
                      : p.base_url || t.noKey}
                    {caps(p.kind).length > 0 &&
                      `. ${capitalize(
                        caps(p.kind)
                          .map((c) => t.caps[c] ?? c)
                          .join(", "),
                      )}`}
                  </span>
                </span>
                <span className="member-actions">
                  {canManage && (
                    <button
                      className="btn-text"
                      onClick={async () => {
                        setError(null);
                        try {
                          await api.deleteProvider(orbit.id, p.id);
                          onChanged();
                        } catch (e) {
                          setError(errorText(t, e));
                        }
                      }}
                    >
                      {t.disconnect}
                    </button>
                  )}
                </span>
              </m.li>
            ))}
          </AnimatePresence>
        </ul>
      )}
      {settings && providers.length > 0 && (
        <section
          className="default-model"
          aria-labelledby="default-model-title"
        >
          <h3 id="default-model-title">{t.defaultModel}</h3>
          <p className="muted">{t.defaultModelHint}</p>
          <fieldset disabled={!canManage} className="config-fields">
            <ModelPicker
              orbitId={orbit.id}
              providers={providers}
              credentialId={settings.default_credential_id}
              model={settings.default_model}
              onChange={(credentialId, model) =>
                saveSettings({
                  ...settings,
                  default_credential_id: credentialId,
                  default_model: model,
                })
              }
            />
          </fieldset>
        </section>
      )}
      {settings && (
        <section
          className={`local-only ${localOnly ? "is-on" : ""}`}
          aria-labelledby="local-only-title"
        >
          <div className="local-only-text">
            <h3 id="local-only-title">{t.localOnly}</h3>
            <p className="muted">
              {localOnly ? t.localOnlyOn : t.localOnlyOff}
            </p>
            {localOnly && cloudCount > 0 && (
              <p className="local-only-warn">
                {t.localOnlyBlocked(cloudCount)}
              </p>
            )}
          </div>
          <button
            type="button"
            role="switch"
            aria-checked={localOnly}
            aria-labelledby="local-only-title"
            className="switch"
            disabled={!canManage}
            onClick={toggleLocal}
          >
            <m.span
              className="switch-knob"
              layout
              transition={{ type: "spring", stiffness: 600, damping: 34 }}
            />
          </button>
        </section>
      )}
      {canManage ? (
        catalog.length > 0 && (
          <ConnectForm
            key={localOnly ? "local" : "all"}
            orbitId={orbit.id}
            catalog={
              localOnly
                ? catalog.filter((c) => c.kind === "openai_compatible")
                : catalog
            }
            localOnly={localOnly}
            onConnected={() => onChanged()}
          />
        )
      ) : (
        <p className="muted">{t.onlyAdminsKeys}</p>
      )}
    </>
  );
}

function capitalize(s: string) {
  return s.charAt(0).toUpperCase() + s.slice(1);
}

export function ConnectForm(props: {
  orbitId: string;
  catalog: ProviderInfo[];
  localOnly: boolean;
  title?: string;
  onConnected: (res: { provider: Provider; models: Model[] }) => void;
}) {
  const { orbitId, catalog, localOnly, onConnected } = props;
  const { t } = useI18n();
  const [kind, setKind] = useState<ProviderKind>(catalog[0].kind);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<{ text: string; field?: string } | null>(
    null,
  );
  const [done, setDone] = useState<string | null>(null);
  const info = catalog.find((c) => c.kind === kind)!;

  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const form = e.currentTarget;
    const f = new FormData(form);
    setBusy(true);
    setError(null);
    setDone(null);
    try {
      const res = await api.addProvider(orbitId, {
        kind,
        name: String(f.get("name") ?? ""),
        base_url: String(f.get("base_url") ?? ""),
        api_key: String(f.get("api_key") ?? ""),
        options: Object.fromEntries(
          (info.options ?? []).map((o) => [
            o.key,
            String(f.get(`opt_${o.key}`) ?? ""),
          ]),
        ),
      });
      form.reset();
      setDone(t.keyWorks(res.models.length));
      onConnected(res);
    } catch (err) {
      setError({
        text: errorText(t, err),
        field: err instanceof ApiError ? err.field : undefined,
      });
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="connect-form" onSubmit={submit} noValidate>
      <h3>{props.title ?? t.connectProvider}</h3>
      {localOnly && <p className="muted">{t.localOnlyForm}</p>}
      <fieldset className="kind-picker">
        <legend className="sr-only">{t.providerKind}</legend>
        {catalog.map((c) => (
          <label key={c.kind} className="kind-option">
            <input
              type="radio"
              name="kind"
              value={c.kind}
              checked={kind === c.kind}
              onChange={() => {
                setKind(c.kind);
                setError(null);
                setDone(null);
              }}
            />
            <span
              className={`provider-mark provider-${c.kind}`}
              aria-hidden="true"
            />
            <span className="kind-text">
              {c.name}
              {t.kindNotes[c.kind] && (
                <span className="muted">{t.kindNotes[c.kind]}</span>
              )}
            </span>
          </label>
        ))}
      </fieldset>

      {info.needs_base_url && (
        <label className="field">
          <span className="field-label">{t.baseUrl}</span>
          <input
            name="base_url"
            type="url"
            inputMode="url"
            placeholder="http://localhost:11434/v1"
            aria-invalid={error?.field === "base_url" || undefined}
            required
          />
          <span className="field-hint">{t.baseUrlHint}</span>
        </label>
      )}
      {info.capabilities.length > 0 && (
        <p className="muted kind-gives">
          {t.keyGives(info.capabilities.map((c) => t.caps[c] ?? c).join(", "))}
        </p>
      )}
      {(info.options ?? []).map((o) =>
        o.choices ? (
          <label key={`${kind}-${o.key}`} className="field">
            <span className="field-label">
              {t.optionLabels[o.key] ?? o.key}
            </span>
            <select
              name={`opt_${o.key}`}
              defaultValue={o.default}
              aria-invalid={error?.field === o.key || undefined}
            >
              {o.choices.map((ch) => (
                <option key={ch} value={ch}>
                  {t.optionChoices[ch] ?? ch}
                </option>
              ))}
            </select>
            {t.optionHints[o.key] && (
              <span className="field-hint">{t.optionHints[o.key]}</span>
            )}
          </label>
        ) : (
          <label key={`${kind}-${o.key}`} className="field">
            <span className="field-label">
              {t.optionLabels[o.key] ?? o.key}
            </span>
            <input
              name={`opt_${o.key}`}
              defaultValue={o.default}
              spellCheck={false}
              autoComplete="off"
              maxLength={200}
              required={o.required}
              aria-invalid={error?.field === o.key || undefined}
            />
            {t.optionHints[o.key] && (
              <span className="field-hint">{t.optionHints[o.key]}</span>
            )}
          </label>
        ),
      )}
      <label className="field">
        <span className="field-label">
          {t.keyLabels[kind] ??
            (info.key_optional ? t.apiKeyOptional : t.apiKey)}
        </span>
        <input
          key={kind}
          name="api_key"
          type="password"
          autoComplete="off"
          spellCheck={false}
          aria-invalid={
            error?.field === "api_key" ||
            error?.text === t.errors.provider_key_invalid ||
            undefined
          }
          required={!info.key_optional}
        />
        {t.keyHints[kind] && (
          <span className="field-hint">{t.keyHints[kind]}</span>
        )}
        {info.keys_url && (
          <a
            className="field-hint"
            href={info.keys_url}
            target="_blank"
            rel="noopener noreferrer"
          >
            {t.getKey}: {new URL(info.keys_url).host}
          </a>
        )}
      </label>
      <label className="field">
        <span className="field-label">{t.providerName}</span>
        <input
          name="name"
          placeholder={info.name}
          maxLength={80}
          aria-invalid={error?.field === "name" || undefined}
        />
        <span className="field-hint">{t.providerNameHint}</span>
      </label>
      {error && (
        <p className="form-error" role="alert">
          {error.text}
        </p>
      )}
      {done && (
        <p className="form-ok" role="status">
          {done}
        </p>
      )}
      <div className="row-actions">
        <button className="btn btn-primary" type="submit" disabled={busy}>
          {busy ? t.connecting : t.connect}
        </button>
      </div>
    </form>
  );
}
