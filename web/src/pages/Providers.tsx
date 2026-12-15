import { AnimatePresence, m } from "motion/react";
import { useEffect, useState, type FormEvent } from "react";
import { api, ApiError, type Orbit, type Provider, type ProviderInfo, type ProviderKind } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";

export function Providers({ orbit, providers, onChanged }: { orbit: Orbit; providers: Provider[]; onChanged: () => void }) {
  const { t } = useI18n();
  const [catalog, setCatalog] = useState<ProviderInfo[]>([]);
  const [error, setError] = useState<string | null>(null);
  const canManage = orbit.role === "owner" || orbit.role === "admin";

  useEffect(() => {
    api.providerCatalog().then(setCatalog, () => setCatalog([]));
  }, []);

  const nameOf = (k: ProviderKind) => catalog.find((c) => c.kind === k)?.name ?? k;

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
              <m.li key={p.id} layout initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }}>
                <span className={`provider-mark provider-${p.kind}`} aria-hidden="true" />
                <span className="member-name">
                  {p.name}
                  <span className="muted">
                    {" "}
                    {p.name !== nameOf(p.kind) && `${nameOf(p.kind)}, `}
                    {p.key_hint ? `${t.keyEnding}${p.key_hint}` : p.base_url || t.noKey}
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
      {canManage ? (
        catalog.length > 0 && <ConnectForm orbitId={orbit.id} catalog={catalog} onConnected={onChanged} />
      ) : (
        <p className="muted">{t.onlyAdminsKeys}</p>
      )}
    </>
  );
}

function ConnectForm({ orbitId, catalog, onConnected }: { orbitId: string; catalog: ProviderInfo[]; onConnected: () => void }) {
  const { t } = useI18n();
  const [kind, setKind] = useState<ProviderKind>(catalog[0].kind);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<{ text: string; field?: string } | null>(null);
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
      });
      form.reset();
      setDone(t.keyWorks(res.models.length));
      onConnected();
    } catch (err) {
      setError({ text: errorText(t, err), field: err instanceof ApiError ? err.field : undefined });
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="connect-form" onSubmit={submit} noValidate>
      <h3>{t.connectProvider}</h3>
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
            <span className={`provider-mark provider-${c.kind}`} aria-hidden="true" />
            <span className="kind-text">
              {c.name}
              {t.kindNotes[c.kind] && <span className="muted">{t.kindNotes[c.kind]}</span>}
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
      <label className="field">
        <span className="field-label">{info.key_optional ? t.apiKeyOptional : t.apiKey}</span>
        <input
          name="api_key"
          type="password"
          autoComplete="off"
          spellCheck={false}
          aria-invalid={error?.field === "api_key" || error?.text === t.errors.provider_key_invalid || undefined}
          required={!info.key_optional}
        />
        {info.keys_url && (
          <a className="field-hint" href={info.keys_url} target="_blank" rel="noopener noreferrer">
            {t.getKey}: {new URL(info.keys_url).host}
          </a>
        )}
      </label>
      <label className="field">
        <span className="field-label">{t.providerName}</span>
        <input name="name" placeholder={info.name} maxLength={80} aria-invalid={error?.field === "name" || undefined} />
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
