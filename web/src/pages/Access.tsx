import { AnimatePresence, m } from "motion/react";
import { useEffect, useState, type FormEvent } from "react";
import {
  api,
  type APIKey,
  type Assistant,
  type Orbit,
  type Version,
} from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";

/** Where people reach a published assistant: the public link, API keys, and versions. */
export function Access(props: {
  orbit: Orbit;
  assistant: Assistant;
  onChange: (a: Assistant) => void;
}) {
  const { orbit, assistant, onChange } = props;
  const { t } = useI18n();
  const [error, setError] = useState<string | null>(null);
  const canEdit = orbit.role !== "viewer";

  const run = async (fn: () => Promise<Assistant | void>) => {
    setError(null);
    try {
      const a = await fn();
      if (a) onChange(a);
    } catch (e) {
      setError(errorText(t, e));
    }
  };

  return (
    <div className="access">
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <PublicLink
        assistant={assistant}
        canEdit={canEdit}
        run={run}
        orbitId={orbit.id}
      />
      <ApiKeys
        ops={assistantKeys(orbit.id, assistant, t.apiExampleQuery)}
        canEdit={canEdit}
        onError={setError}
      />
      <Versions
        orbitId={orbit.id}
        assistant={assistant}
        canEdit={canEdit}
        run={run}
      />
    </div>
  );
}

type Run = (fn: () => Promise<Assistant | void>) => Promise<void>;

function PublicLink({
  orbitId,
  assistant,
  canEdit,
  run,
}: {
  orbitId: string;
  assistant: Assistant;
  canEdit: boolean;
  run: Run;
}) {
  const { t } = useI18n();
  const url = assistant.public.code
    ? `${location.origin}/c/${assistant.public.code}`
    : "";
  const on = assistant.public.enabled;

  return (
    <section className="access-block" aria-labelledby="access-link">
      <h3 id="access-link">{t.publicLink}</h3>
      <p className="muted">{t.publicLinkHint}</p>
      {!assistant.live ? (
        <p className="access-note">{t.publishFirst}</p>
      ) : on ? (
        <>
          <CopyField value={url} label={t.publicLink} />
          <div className="access-actions">
            <a
              className="btn btn-quiet"
              href={url}
              target="_blank"
              rel="noreferrer"
            >
              {t.open}
            </a>
            {canEdit && (
              <>
                <button
                  className="btn-text"
                  onClick={() =>
                    window.confirm(t.confirmNewLink) &&
                    run(() => api.setPublic(orbitId, assistant.id, true, true))
                  }
                >
                  {t.newLink}
                </button>
                <button
                  className="btn-text danger-text"
                  onClick={() =>
                    run(() => api.setPublic(orbitId, assistant.id, false))
                  }
                >
                  {t.disableLink}
                </button>
              </>
            )}
          </div>
        </>
      ) : (
        <>
          {assistant.public.code && <p className="access-note">{t.linkOff}</p>}
          {canEdit && (
            <button
              className="btn btn-quiet"
              onClick={() =>
                run(() => api.setPublic(orbitId, assistant.id, true))
              }
            >
              {t.enableLink}
            </button>
          )}
        </>
      )}
    </section>
  );
}

/** KeyOps reach one app's keys: an assistant's or a flow's. */
export type KeyOps = {
  id: string;
  list: () => Promise<APIKey[]>;
  create: (name: string) => Promise<{ key: APIKey; secret: string }>;
  remove: (keyId: string) => Promise<void>;
  /** example is a curl call made with the shown key. */
  example: (key: string) => string;
  placeholder: string;
};

function assistantKeys(orbitId: string, assistant: Assistant, query: string): KeyOps {
  return {
    id: assistant.id,
    list: () => api.apiKeys(orbitId, assistant.id),
    create: (name) => api.createAPIKey(orbitId, assistant.id, name),
    remove: (keyId) => api.deleteAPIKey(orbitId, assistant.id, keyId),
    placeholder: "mk-…",
    example: (key) =>
      [
        `curl ${location.origin}/api/v1/service/chat \\`,
        `  -H "Authorization: Bearer ${key}" \\`,
        `  -H "Content-Type: application/json" \\`,
        `  -d '{"query": "${query}", "user": "client-42", "stream": false}'`,
      ].join("\n"),
  };
}

export function ApiKeys({
  ops,
  canEdit,
  onError,
}: {
  ops: KeyOps;
  canEdit: boolean;
  onError: (s: string | null) => void;
}) {
  const { t, lang } = useI18n();
  const [keys, setKeys] = useState<APIKey[]>([]);
  const [name, setName] = useState("");
  const [secret, setSecret] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const when = new Intl.DateTimeFormat(lang, {
    day: "numeric",
    month: "short",
    hour: "2-digit",
    minute: "2-digit",
  });

  useEffect(() => {
    // The server lists keys for editors only.
    if (!canEdit) return;
    ops.list().then(setKeys, (e) => onError(errorText(t, e)));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ops.id, canEdit]);

  async function create(e: FormEvent) {
    e.preventDefault();
    if (!name.trim()) return;
    setBusy(true);
    onError(null);
    try {
      const r = await ops.create(name.trim());
      setKeys((k) => [...k, r.key]);
      setSecret(r.secret);
      setName("");
    } catch (err) {
      onError(errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  const shown = secret ?? (keys[0] ? `${keys[0].prefix}…` : ops.placeholder);
  const example = ops.example(shown);

  return (
    <section className="access-block" aria-labelledby="access-api">
      <h3 id="access-api">{t.apiTitle}</h3>
      <p className="muted">{t.apiHint}</p>

      <AnimatePresence initial={false}>
        {secret && (
          <m.div
            className="key-reveal"
            initial={{ opacity: 0, height: 0 }}
            animate={{ opacity: 1, height: "auto" }}
            exit={{ opacity: 0, height: 0 }}
          >
            <p className="key-reveal-note">{t.keyShownOnce}</p>
            <CopyField value={secret} label={t.apiTitle} />
          </m.div>
        )}
      </AnimatePresence>

      {keys.length === 0 ? (
        <p className="access-note">{t.noKeys}</p>
      ) : (
        <ul className="key-list">
          {keys.map((k) => (
            <li key={k.id}>
              <span className="key-name">{k.name}</span>
              <code>{k.prefix}…</code>
              <span className="muted">
                {k.last_used_at
                  ? t.keyUsed(when.format(new Date(k.last_used_at)))
                  : t.keyUnused}
              </span>
              {canEdit && (
                <button
                  className="btn-text danger-text"
                  onClick={async () => {
                    if (!window.confirm(t.confirmRevoke)) return;
                    try {
                      await ops.remove(k.id);
                      setKeys((list) => list.filter((x) => x.id !== k.id));
                      setSecret(null);
                    } catch (err) {
                      onError(errorText(t, err));
                    }
                  }}
                >
                  {t.revoke}
                </button>
              )}
            </li>
          ))}
        </ul>
      )}

      {canEdit && (
        <form className="key-form" onSubmit={create}>
          <label className="field">
            <span className="field-label">{t.keyName}</span>
            <input
              value={name}
              maxLength={60}
              placeholder={t.keyNameExample}
              onChange={(e) => setName(e.target.value)}
            />
          </label>
          <button className="btn btn-quiet" disabled={busy || !name.trim()}>
            {t.createKey}
          </button>
        </form>
      )}

      <details className="api-example">
        <summary>{t.apiExample}</summary>
        <pre>{example}</pre>
      </details>
    </section>
  );
}

function Versions({
  orbitId,
  assistant,
  canEdit,
  run,
}: {
  orbitId: string;
  assistant: Assistant;
  canEdit: boolean;
  run: Run;
}) {
  const { t, lang } = useI18n();
  const [list, setList] = useState<Version[]>([]);
  const when = new Intl.DateTimeFormat(lang, {
    day: "numeric",
    month: "long",
    hour: "2-digit",
    minute: "2-digit",
  });

  useEffect(() => {
    api.versions(orbitId, assistant.id).then(setList, () => undefined);
  }, [orbitId, assistant.id, assistant.live?.id]);

  return (
    <section className="access-block" aria-labelledby="access-versions">
      <h3 id="access-versions">{t.versions}</h3>
      {list.length === 0 ? (
        <p className="access-note">{t.noVersions}</p>
      ) : (
        <ol className="version-list">
          {list.map((v) => (
            <li key={v.id} className={v.live ? "is-live" : undefined}>
              <span className="version-mark" aria-hidden="true" />
              <div>
                <p>
                  <strong>{t.version(v.number)}</strong>
                  {v.live && <span className="version-live">{t.liveNow}</span>}
                </p>
                <p className="muted">
                  {v.published_by}, {when.format(new Date(v.published_at))}
                </p>
                {v.notes && <p>{v.notes}</p>}
              </div>
              {canEdit && (
                <button
                  className="btn-text"
                  onClick={() =>
                    window.confirm(t.confirmRestore) &&
                    run(() => api.restoreVersion(orbitId, assistant.id, v.id))
                  }
                >
                  {t.restore}
                </button>
              )}
            </li>
          ))}
        </ol>
      )}
    </section>
  );
}

export function CopyField({ value, label }: { value: string; label: string }) {
  const { t } = useI18n();
  const [done, setDone] = useState(false);
  return (
    <div className="copy-field">
      <input
        readOnly
        value={value}
        aria-label={label}
        onFocus={(e) => e.currentTarget.select()}
      />
      <button
        className="btn btn-quiet"
        onClick={async () => {
          await navigator.clipboard?.writeText(value).catch(() => undefined);
          setDone(true);
          window.setTimeout(() => setDone(false), 1600);
        }}
      >
        {done ? t.copied : t.copy}
      </button>
    </div>
  );
}
