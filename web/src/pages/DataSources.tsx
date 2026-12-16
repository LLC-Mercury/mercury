import { useCallback, useEffect, useState, type FormEvent } from "react";
import { ApiError, api, request, type Library, type Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { useDataSourcesText } from "./dataSourcesStrings";
import { useLibrarySourcesText } from "./librarySourcesStrings";
import "./knowledge.css";

// --- API (kept here so api.ts stays as it is) ---

type Kind = "web" | "notion" | "gdrive";
type Schedule = "off" | "daily" | "weekly";
type ConnectionLibrary = {
  library_id: string;
  library_name: string;
  source_id: string;
  source_name: string;
  status: "idle" | "syncing" | "error";
  error?: string;
  documents: number;
  last_sync_at?: string;
};
export type DataConnection = {
  id: string;
  kind: Kind;
  name: string;
  /** The workspace, the service account or the host. */
  account: string;
  has_token: boolean;
  status: "idle" | "syncing" | "error";
  error?: string;
  documents: number;
  last_sync_at?: string;
  libraries: ConnectionLibrary[];
};

const base = (orbitId: string) => `/api/v1/orbits/${orbitId}/data-sources`;

const sourcesApi = {
  list: (o: string) => request<{ data: DataConnection[] }>("GET", base(o)).then((r) => r.data),
  connect: (o: string, b: { library_id: string; kind: Kind; name?: string; config?: unknown; token?: string; schedule?: Schedule }) =>
    request<{ id: string }>("POST", base(o), b),
  reconnect: (o: string, id: string, token: string) => request<DataConnection>("POST", `${base(o)}/${id}/reconnect`, { token }),
  disconnect: (o: string, id: string, force: boolean) =>
    request<{ removed_documents: number }>("DELETE", `${base(o)}/${id}${force ? "?force=true" : ""}`),
};

function when(iso: string, lang: string): string {
  return new Date(iso).toLocaleString(lang === "ru" ? "ru-RU" : "en-GB", { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
}

/** The messages of the per-library source code are reused: they already say what went wrong in words. */
function useErrorText() {
  const ds = useDataSourcesText();
  const ls = useLibrarySourcesText();
  const { t } = useI18n();
  return (e: unknown): string => {
    if (e instanceof ApiError) {
      if (ds.errorCodes[e.code]) return ds.errorCodes[e.code];
      if (e.code === "validation" && e.field) {
        const field = ls.fields[e.field] ?? e.field;
        return `${ls.invalid} «${field}»: ${ls.reasons[e.reason ?? ""] ?? e.message}.`;
      }
      if (ls.errors[e.code]) return ls.errors[e.code];
    }
    return errorText(t, e);
  };
}

/** storedError turns a source's "code: message" into words. */
function storedError(ls: ReturnType<typeof useLibrarySourcesText>, raw: string): string {
  const i = raw.indexOf(": ");
  const code = i < 0 ? raw : raw.slice(0, i);
  return ls.errors[code] ?? raw;
}

// --- the page ---

/**
 * DataSources lists every connection to a website, Notion or Google Drive in
 * the orbit, with the knowledge bases that use it and the state of the last
 * sync. Admins connect new sources, replace keys and disconnect; others read.
 */
export function DataSources({ orbit }: { orbit: Orbit }) {
  const st = useDataSourcesText();
  const errText = useErrorText();
  const admin = orbit.role === "owner" || orbit.role === "admin";
  const [list, setList] = useState<DataConnection[] | null>(null);
  const [libraries, setLibraries] = useState<Library[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      setList(await sourcesApi.list(orbit.id));
      setError(null);
    } catch (e) {
      setError(errText(e));
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id]);

  useEffect(() => {
    void load();
    api.libraries(orbit.id).then(
      (l) => setLibraries(l.filter((x) => x.kind !== "external")),
      () => undefined,
    );
  }, [orbit.id, load]);

  // A sync that is running finishes by itself: look again while one is.
  const syncing = (list ?? []).some((c) => c.status === "syncing");
  useEffect(() => {
    if (!syncing) return;
    const t = setInterval(() => void load(), 2500);
    return () => clearInterval(t);
  }, [syncing, load]);

  return (
    <section className="ds">
      <header className="kp-head">
        <div>
          <h3 className="kp-title">{st.title}</h3>
          <p className="field-hint">{st.lead}</p>
        </div>
      </header>
      {!admin && <p className="field-hint">{st.adminOnly}</p>}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {notice && (
        <p className="kp-notice" role="status">
          {notice}
        </p>
      )}
      {list && list.length === 0 && <p className="muted">{st.empty}</p>}
      <ul className="ds-list">
        {(list ?? []).map((c) => (
          <Connection
            key={c.id}
            orbit={orbit}
            conn={c}
            admin={admin}
            onChanged={(msg) => {
              setNotice(msg ?? null);
              void load();
            }}
          />
        ))}
      </ul>
      {admin && (
        <ConnectForm
          orbitId={orbit.id}
          libraries={libraries}
          onConnected={() => {
            setNotice(st.connected);
            void load();
          }}
        />
      )}
    </section>
  );
}

function Connection(props: { orbit: Orbit; conn: DataConnection; admin: boolean; onChanged: (notice?: string) => void }) {
  const { orbit, conn, admin, onChanged } = props;
  const st = useDataSourcesText();
  const ls = useLibrarySourcesText();
  const { lang } = useI18n();
  const errText = useErrorText();
  const [token, setToken] = useState<string | null>(null);
  const [warn, setWarn] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function run(fn: () => Promise<void>) {
    setBusy(true);
    setError(null);
    try {
      await fn();
    } catch (e) {
      if (e instanceof ApiError && e.code === "in_use") setWarn(true);
      else setError(errText(e));
    } finally {
      setBusy(false);
    }
  }

  const disconnect = (force: boolean) =>
    run(async () => {
      if (!force && conn.documents === 0 && !window.confirm(st.disconnectConfirm)) return;
      const r = await sourcesApi.disconnect(orbit.id, conn.id, force);
      onChanged(st.removed(r.removed_documents));
    });

  const facts = [
    conn.status === "syncing" ? st.status.syncing : conn.last_sync_at ? st.lastSync(when(conn.last_sync_at, lang)) : st.never,
    st.documents(conn.documents),
  ];
  return (
    <li className="ds-item" data-status={conn.status}>
      <span className="ds-kind" data-kind={conn.kind}>
        {st.kinds[conn.kind]}
      </span>
      <div className="ds-main">
        <span className="ds-name">{conn.account || conn.name}</span>
        {conn.account && conn.name !== conn.account && <span className="field-hint">{conn.name}</span>}
        <span className="field-hint">
          <span className="ds-badge" data-status={conn.status}>
            {st.status[conn.status]}
          </span>{" "}
          {facts.join(" · ")}
        </span>
        {conn.status === "error" && conn.error && <span className="doc-error">{storedError(ls, conn.error)}</span>}
        <span className="ds-libs">
          <span className="field-hint">{st.usedBy}:</span>
          {conn.libraries.length === 0 ? (
            <span className="muted">{st.noLibraries}</span>
          ) : (
            conn.libraries.map((l) => (
              <span className="ds-chip" key={l.source_id} data-status={l.status} title={l.error ? storedError(ls, l.error) : undefined}>
                {l.library_name}
              </span>
            ))
          )}
        </span>
        {error && (
          <span className="form-error" role="alert">
            {error}
          </span>
        )}
        {warn && (
          <div className="nudge-text ds-warn" role="alert">
            <strong>{st.inUseTitle}</strong>
            <p>{st.inUseText(conn.documents)}</p>
            <ul>
              {conn.libraries.map((l) => (
                <li key={l.source_id}>
                  {l.library_name} ({st.documents(l.documents)})
                </li>
              ))}
            </ul>
            <div className="row-actions">
              <button className="btn btn-primary" disabled={busy} onClick={() => disconnect(true)}>
                {busy ? st.disconnecting : st.disconnectAnyway}
              </button>
              <button className="btn btn-quiet" disabled={busy} onClick={() => setWarn(false)}>
                {st.cancel}
              </button>
            </div>
          </div>
        )}
        {token !== null && (
          <form
            className="ds-token"
            onSubmit={(e) => {
              e.preventDefault();
              void run(async () => {
                await sourcesApi.reconnect(orbit.id, conn.id, token.trim());
                setToken(null);
                onChanged(st.reconnected);
              });
            }}
          >
            {conn.kind === "gdrive" ? (
              <textarea
                className="secret-area"
                rows={3}
                autoComplete="off"
                spellCheck={false}
                autoFocus
                aria-label={st.driveKey}
                placeholder='{"type": "service_account", …}'
                value={token}
                onChange={(e) => setToken(e.target.value)}
              />
            ) : (
              <input
                type="password"
                autoComplete="off"
                spellCheck={false}
                autoFocus
                aria-label={st.notionToken}
                placeholder="ntn_…"
                value={token}
                onChange={(e) => setToken(e.target.value)}
              />
            )}
            <button className="btn btn-quiet btn-small" disabled={busy || !token.trim()}>
              {busy ? st.saving : st.saveToken}
            </button>
            <button type="button" className="btn-text" onClick={() => setToken(null)}>
              {st.cancel}
            </button>
          </form>
        )}
      </div>
      {admin && (
        <div className="ds-actions">
          {conn.kind !== "web" && token === null && (
            <button className="btn-text" disabled={busy} onClick={() => setToken("")}>
              {st.reconnect}
            </button>
          )}
          {!warn && (
            <button className="btn-text" disabled={busy} onClick={() => disconnect(false)}>
              {st.disconnect}
            </button>
          )}
        </div>
      )}
    </li>
  );
}

function ConnectForm(props: { orbitId: string; libraries: Library[]; onConnected: () => void }) {
  const { orbitId, libraries, onConnected } = props;
  const st = useDataSourcesText();
  const errText = useErrorText();
  const [kind, setKind] = useState<Kind>("notion");
  const [libraryId, setLibraryId] = useState("");
  const [name, setName] = useState("");
  const [url, setUrl] = useState("");
  const [token, setToken] = useState("");
  const [schedule, setSchedule] = useState<Schedule>("off");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    setLibraryId((cur) => cur || libraries[0]?.id || "");
  }, [libraries]);

  async function connect(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await sourcesApi.connect(orbitId, {
        library_id: libraryId,
        kind,
        name: name.trim() || undefined,
        config: kind === "web" ? { url: url.trim() } : undefined,
        token: kind === "web" ? undefined : token.trim(),
        schedule,
      });
      setName("");
      setUrl("");
      setToken("");
      onConnected();
    } catch (err) {
      setError(errText(err));
    } finally {
      setBusy(false);
    }
  }

  const ready = libraryId !== "" && (kind === "web" ? url.trim() !== "" : token.trim() !== "");
  return (
    <form className="ds-form" onSubmit={connect} noValidate>
      <h4 className="kp-subtitle">{st.connectTitle}</h4>
      {libraries.length === 0 ? (
        <p className="nudge-text">{st.noLibraries2}</p>
      ) : (
        <>
          <div className="field">
            <span className="field-label">{st.kind}</span>
            <div className="segmented" role="radiogroup" aria-label={st.kind}>
              {(["notion", "gdrive", "web"] as Kind[]).map((k) => (
                <button key={k} type="button" role="radio" aria-checked={kind === k} onClick={() => setKind(k)}>
                  {st.kinds[k]}
                </button>
              ))}
            </div>
            <span className="field-hint">{kind === "notion" ? st.hintNotion : kind === "gdrive" ? st.hintDrive : st.hintSite}</span>
          </div>
          <label className="field">
            <span className="field-label">{st.library}</span>
            <select value={libraryId} onChange={(e) => setLibraryId(e.target.value)}>
              {libraries.map((l) => (
                <option key={l.id} value={l.id}>
                  {l.name}
                </option>
              ))}
            </select>
          </label>
          {kind === "web" ? (
            <label className="field">
              <span className="field-label">{st.url}</span>
              <input type="url" inputMode="url" placeholder="https://help.example.com/docs/" value={url} maxLength={2000} onChange={(e) => setUrl(e.target.value)} />
            </label>
          ) : kind === "gdrive" ? (
            <label className="field">
              <span className="field-label">{st.driveKey}</span>
              <textarea className="secret-area" rows={4} autoComplete="off" spellCheck={false} placeholder='{"type": "service_account", …}' value={token} onChange={(e) => setToken(e.target.value)} />
            </label>
          ) : (
            <label className="field">
              <span className="field-label">{st.notionToken}</span>
              <input type="password" autoComplete="off" spellCheck={false} placeholder="ntn_…" value={token} onChange={(e) => setToken(e.target.value)} />
            </label>
          )}
          <div className="field-pair">
            <label className="field">
              <span className="field-label">{st.name}</span>
              <input type="text" value={name} maxLength={80} onChange={(e) => setName(e.target.value)} />
            </label>
            <label className="field">
              <span className="field-label">{st.schedule}</span>
              <select value={schedule} onChange={(e) => setSchedule(e.target.value as Schedule)}>
                {(["off", "daily", "weekly"] as Schedule[]).map((v) => (
                  <option key={v} value={v}>
                    {st.schedules[v]}
                  </option>
                ))}
              </select>
            </label>
          </div>
        </>
      )}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {libraries.length > 0 && (
        <div className="row-actions">
          <button className="btn btn-primary" disabled={busy || !ready}>
            {busy ? st.connecting : st.connect}
          </button>
        </div>
      )}
    </form>
  );
}
