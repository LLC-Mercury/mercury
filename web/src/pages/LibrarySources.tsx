import { AnimatePresence, m } from "motion/react";
import { useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { ApiError, request, type Library, type LibraryDocument, type Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import "./library-sources.css";
import { useLibrarySourcesText, type LibrarySourcesText } from "./librarySourcesStrings";

// --- API (kept here so api.ts stays as it is) ---

export type SourceKind = "web" | "notion" | "gdrive";
export type SourceSchedule = "off" | "daily" | "weekly";
type WebConfig = {
  url: string;
  max_pages: number;
  max_depth: number;
  same_path: boolean;
  include: string[] | null;
  exclude: string[] | null;
  use_sitemap: boolean;
};
type NotionConfig = { root_pages: string[] | null; workspace?: string };
type GDriveConfig = {
  folders: string[] | null;
  include: string[] | null;
  exclude: string[] | null;
  max_pages: number;
  max_depth: number;
  service_account?: string;
};
export type LibrarySource = {
  id: string;
  library_id: string;
  kind: SourceKind;
  name: string;
  config: WebConfig | NotionConfig | GDriveConfig;
  has_token: boolean;
  schedule: SourceSchedule;
  status: "idle" | "syncing" | "error";
  error?: string;
  pages: number;
  result: { added: number; updated: number; unchanged: number; removed: number; skipped: number; failed: number };
  last_sync_at?: string;
  next_sync_at?: string;
  created_at: string;
  updated_at: string;
};
type SourceInput = {
  kind?: SourceKind;
  name?: string;
  config?: Partial<WebConfig> | { root_pages: string[] } | Partial<GDriveConfig>;
  token?: string;
  schedule?: SourceSchedule;
};
type SourcePreview = {
  kind: SourceKind;
  title?: string;
  urls?: string[];
  workspace?: string;
  pages?: { id: string; title: string; url: string }[];
  service_account?: string;
  files?: { id: string; name: string; mime: string; url: string }[];
};
/** A document as the list returns it: with its source, when a source made it. */
export type SourcedDocument = LibraryDocument & { source_id?: string; source_url?: string };

const base = (orbitId: string, libraryId: string) => `/api/v1/orbits/${orbitId}/libraries/${libraryId}/sources`;

const sourcesApi = {
  list: (o: string, l: string) => request<{ data: LibrarySource[] }>("GET", base(o, l)).then((r) => r.data),
  create: (o: string, l: string, b: SourceInput) => request<LibrarySource>("POST", base(o, l), b),
  preview: (o: string, l: string, b: SourceInput) => request<SourcePreview>("POST", `${base(o, l)}/preview`, b),
  update: (o: string, l: string, id: string, b: SourceInput) => request<LibrarySource>("PATCH", `${base(o, l)}/${id}`, b),
  remove: (o: string, l: string, id: string) =>
    request<{ removed_documents: number }>("DELETE", `${base(o, l)}/${id}`),
  sync: (o: string, l: string, id: string) => request<LibrarySource>("POST", `${base(o, l)}/${id}/sync`, {}),
};

// --- errors ---

function detailed(st: LibrarySourcesText, code: string, detail: string): string {
  const text = st.errors[code];
  if (code === "gdrive_not_shared") {
    // The server names the service account to share with; say it in our words.
    const email = /[\w.+-]+@[\w.-]+\.[a-z]{2,}/i.exec(detail)?.[0];
    return email ? `${text} ${st.shareWith(email)}` : text;
  }
  return st.withDetail.includes(code) && detail ? `${text} (${detail})` : text;
}

function useErrorText() {
  const st = useLibrarySourcesText();
  const { t } = useI18n();
  return (e: unknown): string => {
    if (e instanceof ApiError) {
      if (e.code === "validation" && e.field) {
        const field = st.fields[e.field] ?? e.field;
        return `${st.invalid} «${field}»: ${st.reasons[e.reason ?? ""] ?? e.message}.`;
      }
      if (st.errors[e.code]) return detailed(st, e.code, e.message);
    }
    return errorText(t, e);
  };
}

/** storedError turns a source's "code: message" into words. */
function storedError(st: LibrarySourcesText, raw: string): string {
  const i = raw.indexOf(": ");
  const code = i < 0 ? raw : raw.slice(0, i);
  const detail = i < 0 ? "" : raw.slice(i + 2);
  return st.errors[code] ? detailed(st, code, detail) : raw;
}

function lines(s: string): string[] {
  return s
    .split("\n")
    .map((x) => x.trim())
    .filter(Boolean);
}

function when(iso: string, lang: string): string {
  return new Date(iso).toLocaleString(lang === "ru" ? "ru-RU" : "en-GB", {
    day: "numeric",
    month: "short",
    hour: "2-digit",
    minute: "2-digit",
  });
}

// --- the section ---

/**
 * LibrarySources lists a library's websites and Notion workspaces and adds
 * new ones. It sits above the documents; while a source syncs it checks
 * back every two seconds, and tells the page when a sync is over.
 */
export function LibrarySources(props: {
  orbit: Orbit;
  library: Library;
  docs: LibraryDocument[];
  onChanged?: () => void;
}) {
  const { orbit, library, docs, onChanged } = props;
  const st = useLibrarySourcesText();
  const canEdit = orbit.role !== "viewer";
  const [sources, setSources] = useState<LibrarySource[]>([]);
  const [open, setOpen] = useState<SourceKind | null>(null);
  const syncing = useRef(new Set<string>());
  const changed = useRef(onChanged);
  changed.current = onChanged;

  const load = () =>
    sourcesApi
      .list(orbit.id, library.id)
      .then((list) => {
        let ended = false;
        for (const s of list) {
          if (s.status === "syncing") syncing.current.add(s.id);
          else if (syncing.current.delete(s.id)) ended = true;
        }
        setSources(list);
        if (ended) changed.current?.();
      })
      .catch(() => undefined);

  useEffect(() => {
    load();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id, library.id]);

  const busy = sources.some((s) => s.status === "syncing");
  useEffect(() => {
    if (!busy) return;
    const id = window.setInterval(load, 2000);
    return () => window.clearInterval(id);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [busy, orbit.id, library.id]);

  const put = (s: LibrarySource) => {
    if (s.status === "syncing") syncing.current.add(s.id);
    setSources((list) => {
      const i = list.findIndex((x) => x.id === s.id);
      if (i < 0) return [...list, s];
      const next = list.slice();
      next[i] = s;
      return next;
    });
  };

  if (!canEdit && sources.length === 0) return null;

  return (
    <section className="lib-sources" aria-label={st.title}>
      {canEdit && (
        <div className="lib-sources-add">
          <span className="muted">{st.or}</span>
          <div className="lib-sources-buttons">
            {(["web", "notion", "gdrive"] as SourceKind[]).map((k) => (
              <button
                key={k}
                type="button"
                className="btn btn-quiet btn-small"
                data-active={open === k || undefined}
                aria-expanded={open === k}
                onClick={() => setOpen((o) => (o === k ? null : k))}
              >
                <KindMark kind={k} />
                {k === "web" ? st.addSite : k === "notion" ? st.addNotion : st.addDrive}
              </button>
            ))}
          </div>
        </div>
      )}
      <AnimatePresence initial={false} mode="wait">
        {open && (
          <m.div
            key={open}
            className="lib-source-form-wrap"
            initial={{ height: 0, opacity: 0 }}
            animate={{ height: "auto", opacity: 1 }}
            exit={{ height: 0, opacity: 0 }}
            transition={{ duration: 0.2 }}
          >
            <SourceForm
              orbit={orbit}
              library={library}
              kind={open}
              onCancel={() => setOpen(null)}
              onAdded={(s) => {
                put(s);
                setOpen(null);
              }}
            />
          </m.div>
        )}
      </AnimatePresence>
      {sources.length > 0 && (
        <ul className="lib-source-list">
          <AnimatePresence initial={false}>
            {sources.map((s) => (
              <m.li
                key={s.id}
                layout="position"
                initial={{ opacity: 0 }}
                animate={{ opacity: 1 }}
                exit={{ opacity: 0 }}
              >
                <SourceRow
                  orbit={orbit}
                  library={library}
                  source={s}
                  docCount={docs.filter((d) => (d as SourcedDocument).source_id === s.id).length}
                  onChange={put}
                  onRemoved={() => {
                    setSources((list) => list.filter((x) => x.id !== s.id));
                    changed.current?.();
                  }}
                />
              </m.li>
            ))}
          </AnimatePresence>
        </ul>
      )}
    </section>
  );
}

function KindMark({ kind }: { kind: SourceKind }) {
  return (
    <span className="source-mark" data-kind={kind} aria-hidden="true">
      {kind === "web" ? (
        <svg viewBox="0 0 16 16" width="14" height="14">
          <circle cx="8" cy="8" r="6.25" fill="none" stroke="currentColor" strokeWidth="1.4" />
          <path d="M1.9 8h12.2M8 1.75c2 2.1 2 10.4 0 12.5M8 1.75c-2 2.1-2 10.4 0 12.5" fill="none" stroke="currentColor" strokeWidth="1.2" />
        </svg>
      ) : kind === "notion" ? (
        <svg viewBox="0 0 16 16" width="14" height="14">
          <rect x="2" y="1.75" width="12" height="12.5" rx="2" fill="none" stroke="currentColor" strokeWidth="1.4" />
          <path d="M5.5 11V5l5 6V5" fill="none" stroke="currentColor" strokeWidth="1.4" strokeLinejoin="round" />
        </svg>
      ) : (
        <svg viewBox="0 0 16 16" width="14" height="14">
          <path
            d="M5.6 2h4.8l4.1 7.1-2.4 4.1H3.9L1.5 9.1zM5.6 2l4.1 7.1H14.5M9.7 9.1l-2.4 4.1M5.6 2L1.5 9.1h8.2"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.3"
            strokeLinejoin="round"
          />
        </svg>
      )}
    </span>
  );
}

// --- adding ---

function SourceForm(props: {
  orbit: Orbit;
  library: Library;
  kind: SourceKind;
  onCancel: () => void;
  onAdded: (s: LibrarySource) => void;
}) {
  const { orbit, library, kind, onCancel, onAdded } = props;
  const st = useLibrarySourcesText();
  const errText = useErrorText();
  const [url, setUrl] = useState("");
  const [maxPages, setMaxPages] = useState(50);
  const [maxDepth, setMaxDepth] = useState(2);
  const [samePath, setSamePath] = useState(true);
  const [useSitemap, setUseSitemap] = useState(true);
  const [include, setInclude] = useState("");
  const [exclude, setExclude] = useState("");
  const [token, setToken] = useState("");
  const [roots, setRoots] = useState("");
  const [folders, setFolders] = useState("");
  const [driveDepth, setDriveDepth] = useState(5);
  const [drivePages, setDrivePages] = useState(200);
  const [schedule, setSchedule] = useState<SourceSchedule>("off");
  const [state, setState] = useState<"idle" | "checking" | "adding">("idle");
  const [preview, setPreview] = useState<SourcePreview | null>(null);
  const [error, setError] = useState<string | null>(null);

  const input = (): SourceInput =>
    kind === "gdrive"
      ? {
          kind,
          schedule,
          token: token.trim(),
          config: {
            folders: lines(folders),
            max_pages: drivePages,
            max_depth: driveDepth,
            include: lines(include),
            exclude: lines(exclude),
          },
        }
      : kind === "web"
      ? {
          kind,
          schedule,
          config: {
            url: url.trim(),
            max_pages: maxPages,
            max_depth: maxDepth,
            same_path: samePath,
            use_sitemap: useSitemap,
            include: lines(include),
            exclude: lines(exclude),
          },
        }
      : { kind, schedule, token: token.trim(), config: { root_pages: lines(roots) } };

  // Anything changed after a check makes the check stale.
  const edit =
    <T,>(set: (v: T) => void) =>
    (v: T) => {
      set(v);
      setPreview(null);
    };

  async function check() {
    setState("checking");
    setError(null);
    try {
      setPreview(await sourcesApi.preview(orbit.id, library.id, input()));
    } catch (e) {
      setPreview(null);
      setError(errText(e));
    } finally {
      setState("idle");
    }
  }

  async function add(e: FormEvent) {
    e.preventDefault();
    setState("adding");
    setError(null);
    try {
      onAdded(await sourcesApi.create(orbit.id, library.id, input()));
    } catch (err) {
      setError(errText(err));
      setState("idle");
    }
  }

  const ready = kind === "web" ? url.trim() !== "" : token.trim() !== "";

  return (
    <form className="lib-source-form" onSubmit={add} noValidate>
      <h3>
        <KindMark kind={kind} />
        {kind === "web" ? st.siteTitle : kind === "notion" ? st.notionTitle : st.driveTitle}
      </h3>
      {kind === "web" ? (
        <>
          <label className="field">
            <span className="field-label">{st.url}</span>
            <input
              type="url"
              inputMode="url"
              autoFocus
              placeholder={st.urlPlaceholder}
              value={url}
              maxLength={2000}
              onChange={(e) => edit(setUrl)(e.target.value)}
            />
            <span className="field-hint">{st.urlHint}</span>
          </label>
          <details className="lib-source-more">
            <summary>{st.crawlSettings}</summary>
            <div className="field-pair">
              <label className="field">
                <span className="field-label">{st.maxPages}</span>
                <input
                  type="number"
                  min={1}
                  max={500}
                  value={maxPages}
                  onChange={(e) => edit(setMaxPages)(Number(e.target.value))}
                />
              </label>
              <label className="field">
                <span className="field-label">{st.maxDepth}</span>
                <input
                  type="number"
                  min={0}
                  max={5}
                  value={maxDepth}
                  onChange={(e) => edit(setMaxDepth)(Number(e.target.value))}
                />
              </label>
            </div>
            <p className="field-hint">{st.maxDepthHint}</p>
            <label className="check">
              <input type="checkbox" checked={samePath} onChange={(e) => edit(setSamePath)(e.target.checked)} />
              {st.samePath}
            </label>
            <label className="check">
              <input type="checkbox" checked={useSitemap} onChange={(e) => edit(setUseSitemap)(e.target.checked)} />
              {st.useSitemap}
            </label>
            <div className="field-pair">
              <label className="field">
                <span className="field-label">{st.include}</span>
                <textarea rows={2} value={include} onChange={(e) => edit(setInclude)(e.target.value)} />
              </label>
              <label className="field">
                <span className="field-label">{st.exclude}</span>
                <textarea rows={2} value={exclude} onChange={(e) => edit(setExclude)(e.target.value)} />
              </label>
            </div>
            <p className="field-hint">{st.patternsHint}</p>
          </details>
        </>
      ) : kind === "gdrive" ? (
        <>
          <ol className="lib-source-steps">
            {st.driveSteps.map((x) => (
              <li key={x}>{x}</li>
            ))}
          </ol>
          <label className="field">
            <span className="field-label">{st.driveKey}</span>
            <textarea
              className="secret-area"
              rows={4}
              autoComplete="off"
              autoCorrect="off"
              autoCapitalize="off"
              spellCheck={false}
              autoFocus
              placeholder='{"type": "service_account", …}'
              value={token}
              onChange={(e) => edit(setToken)(e.target.value)}
            />
            <span className="field-hint">{st.driveKeyHint}</span>
          </label>
          <label className="field">
            <span className="field-label">{st.driveFolders}</span>
            <textarea
              rows={2}
              placeholder="https://drive.google.com/drive/folders/…"
              value={folders}
              onChange={(e) => edit(setFolders)(e.target.value)}
            />
            <span className="field-hint">{st.driveFoldersHint}</span>
          </label>
          <details className="lib-source-more">
            <summary>{st.driveSettings}</summary>
            <div className="field-pair">
              <label className="field">
                <span className="field-label">{st.maxFiles}</span>
                <input
                  type="number"
                  min={1}
                  max={2000}
                  value={drivePages}
                  onChange={(e) => edit(setDrivePages)(Number(e.target.value))}
                />
              </label>
              <label className="field">
                <span className="field-label">{st.folderDepth}</span>
                <input
                  type="number"
                  min={0}
                  max={10}
                  value={driveDepth}
                  onChange={(e) => edit(setDriveDepth)(Number(e.target.value))}
                />
              </label>
            </div>
            <p className="field-hint">{st.folderDepthHint}</p>
            <div className="field-pair">
              <label className="field">
                <span className="field-label">{st.includeNames}</span>
                <textarea rows={2} value={include} onChange={(e) => edit(setInclude)(e.target.value)} />
              </label>
              <label className="field">
                <span className="field-label">{st.excludeNames}</span>
                <textarea rows={2} value={exclude} onChange={(e) => edit(setExclude)(e.target.value)} />
              </label>
            </div>
            <p className="field-hint">{st.namesHint}</p>
          </details>
        </>
      ) : (
        <>
          <ol className="lib-source-steps">
            {st.notionSteps.map((s) => (
              <li key={s}>{s}</li>
            ))}
          </ol>
          <label className="field">
            <span className="field-label">{st.token}</span>
            <input
              type="password"
              autoComplete="off"
              spellCheck={false}
              autoFocus
              placeholder="ntn_…"
              value={token}
              onChange={(e) => edit(setToken)(e.target.value)}
            />
            <span className="field-hint">{st.tokenHint}</span>
          </label>
          <label className="field">
            <span className="field-label">{st.rootPages}</span>
            <textarea
              rows={2}
              placeholder="https://www.notion.so/…"
              value={roots}
              onChange={(e) => edit(setRoots)(e.target.value)}
            />
            <span className="field-hint">{st.rootPagesHint}</span>
          </label>
        </>
      )}
      <label className="field lib-source-schedule">
        <span className="field-label">{st.schedule}</span>
        <select value={schedule} onChange={(e) => setSchedule(e.target.value as SourceSchedule)}>
          {(["off", "daily", "weekly"] as SourceSchedule[]).map((s) => (
            <option key={s} value={s}>
              {st.schedules[s]}
            </option>
          ))}
        </select>
      </label>

      <AnimatePresence initial={false}>
        {preview && (
          <m.div
            className="lib-source-preview"
            initial={{ opacity: 0, y: -4 }}
            animate={{ opacity: 1, y: 0 }}
            exit={{ opacity: 0 }}
          >
            <PreviewList st={st} preview={preview} />
          </m.div>
        )}
      </AnimatePresence>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <div className="row-actions">
        <button type="button" className="btn btn-quiet" disabled={!ready || state !== "idle"} onClick={check}>
          {state === "checking" ? st.checking : st.check}
        </button>
        <button className="btn btn-primary" disabled={!ready || state !== "idle"}>
          {state === "adding" ? st.adding : kind === "web" ? st.addAndLoad : st.connect}
        </button>
        <button type="button" className="btn-text" onClick={onCancel}>
          {st.cancel}
        </button>
      </div>
    </form>
  );
}

function PreviewList({ st, preview }: { st: LibrarySourcesText; preview: SourcePreview }) {
  let head: string;
  let items: ReactNode[];
  if (preview.kind === "gdrive") {
    const files = preview.files ?? [];
    head = files.length > 0 ? st.previewDrive(preview.service_account ?? "") : st.previewDriveNone(preview.service_account ?? "");
    items = files.map((f) => <li key={f.id}>{f.name}</li>);
  } else if (preview.kind === "web") {
    const urls = preview.urls ?? [];
    head = urls.length > 1 ? st.previewSite(preview.title ?? "") : st.previewNone;
    items = urls.map((u) => <li key={u}>{u}</li>);
  } else {
    const pages = preview.pages ?? [];
    head = pages.length > 0 ? st.previewNotion(preview.workspace ?? "") : st.previewNotionNone;
    items = pages.map((p) => <li key={p.id}>{p.title}</li>);
  }
  return (
    <>
      <p>{head}</p>
      {items.length > 0 && <ul data-kind={preview.kind}>{items}</ul>}
    </>
  );
}

// --- one source ---

function SourceRow(props: {
  orbit: Orbit;
  library: Library;
  source: LibrarySource;
  docCount: number;
  onChange: (s: LibrarySource) => void;
  onRemoved: () => void;
}) {
  const { orbit, library, source: s, docCount, onChange, onRemoved } = props;
  const st = useLibrarySourcesText();
  const { lang } = useI18n();
  const errText = useErrorText();
  const canEdit = orbit.role !== "viewer";
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [newToken, setNewToken] = useState<string | null>(null);

  async function run(fn: () => Promise<void>) {
    setBusy(true);
    setError(null);
    try {
      await fn();
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(false);
    }
  }

  const drive = s.config as GDriveConfig;
  const where =
    s.kind === "web"
      ? (s.config as WebConfig).url
      : s.kind === "gdrive"
        ? [drive.service_account, (drive.folders ?? []).length > 0 ? st.folders((drive.folders ?? []).length) : st.sharedWithMe]
            .filter(Boolean)
            .join(" · ")
        : ((s.config as NotionConfig).root_pages ?? []).length > 0
        ? `${(s.config as NotionConfig).workspace ?? "Notion"} · ${((s.config as NotionConfig).root_pages ?? []).length}`
        : ((s.config as NotionConfig).workspace ?? "");
  const facts: string[] = [];
  if (s.status === "syncing") facts.push(st.syncing(s.pages));
  else {
    facts.push(st.idle(s.pages));
    facts.push(s.last_sync_at ? st.synced(when(s.last_sync_at, lang)) : st.never);
    if (s.last_sync_at && s.status !== "error") facts.push(st.result(s.result));
  }
  if (s.schedule !== "off" && s.next_sync_at && s.status !== "syncing") facts.push(st.next(when(s.next_sync_at, lang)));

  return (
    <div className="lib-source" data-status={s.status}>
      <KindMark kind={s.kind} />
      <div className="lib-source-main">
        <span className="lib-source-name">{s.name}</span>
        {where && where !== s.name && <span className="lib-source-where">{where}</span>}
        <span className="lib-source-facts">
          {s.status === "syncing" && <span className="lib-source-pulse" aria-hidden="true" />}
          {facts.join(" · ")}
        </span>
        {s.status === "error" && s.error && <span className="doc-error">{storedError(st, s.error)}</span>}
        {error && (
          <span className="doc-error" role="alert">
            {error}
          </span>
        )}
        {newToken !== null && (
          <form
            className="lib-source-token"
            onSubmit={(e) => {
              e.preventDefault();
              run(async () => {
                onChange(await sourcesApi.update(orbit.id, library.id, s.id, { token: newToken.trim() }));
                setNewToken(null);
              });
            }}
          >
            {s.kind === "gdrive" ? (
              <textarea
                className="secret-area"
                rows={3}
                autoComplete="off"
                spellCheck={false}
                autoFocus
                aria-label={st.driveKey}
                placeholder='{"type": "service_account", …}'
                value={newToken}
                onChange={(e) => setNewToken(e.target.value)}
              />
            ) : (
              <input
                type="password"
                autoComplete="off"
                spellCheck={false}
                autoFocus
                aria-label={st.token}
                placeholder="ntn_…"
                value={newToken}
                onChange={(e) => setNewToken(e.target.value)}
              />
            )}
            <button className="btn btn-quiet btn-small" disabled={busy || !newToken.trim()}>
              {st.saveToken}
            </button>
            <button type="button" className="btn-text" onClick={() => setNewToken(null)}>
              {st.cancel}
            </button>
          </form>
        )}
      </div>
      <div className="lib-source-actions">
        {canEdit ? (
          <select
            aria-label={st.schedule}
            value={s.schedule}
            disabled={busy}
            onChange={(e) =>
              run(async () => onChange(await sourcesApi.update(orbit.id, library.id, s.id, { schedule: e.target.value as SourceSchedule })))
            }
          >
            {(["off", "daily", "weekly"] as SourceSchedule[]).map((v) => (
              <option key={v} value={v}>
                {st.schedules[v]}
              </option>
            ))}
          </select>
        ) : (
          <span className="muted">{st.schedules[s.schedule]}</span>
        )}
        {canEdit && (
          <>
            <button
              className="btn-text"
              disabled={busy || s.status === "syncing"}
              onClick={() => run(async () => onChange(await sourcesApi.sync(orbit.id, library.id, s.id)))}
            >
              {st.sync}
            </button>
            {s.kind !== "web" && newToken === null && (
              <button className="btn-text" disabled={busy} onClick={() => setNewToken("")}>
                {s.kind === "gdrive" ? st.replaceKey : st.replaceToken}
              </button>
            )}
            <button
              className="btn-text danger-text"
              disabled={busy}
              onClick={() => {
                if (!window.confirm(st.removeConfirm(s.name, docCount || s.pages))) return;
                run(async () => {
                  await sourcesApi.remove(orbit.id, library.id, s.id);
                  onRemoved();
                });
              }}
            >
              {st.remove}
            </button>
          </>
        )}
      </div>
    </div>
  );
}

// --- documents made by a source ---

function sourceKindOf(url: string): SourceKind {
  try {
    const host = new URL(url).hostname;
    if (host === "drive.google.com" || host === "docs.google.com") return "gdrive";
    return host === "notion.so" || host.endsWith(".notion.so") || host.endsWith(".notion.site") ? "notion" : "web";
  } catch {
    return "web";
  }
}

/** isSourced tells documents a source made from uploaded files. */
export function isSourced(doc: LibraryDocument): boolean {
  return Boolean((doc as SourcedDocument).source_id);
}

/** SourceFileBadge stands in for the file badge of a document a source made. */
export function SourceFileBadge({ doc }: { doc: LibraryDocument }) {
  const url = (doc as SourcedDocument).source_url ?? "";
  const kind = sourceKindOf(url);
  return (
    <span className="file-badge source-file-badge" data-ext={kind} aria-hidden="true">
      {kind === "web" ? "WEB" : kind === "notion" ? "N" : "G"}
    </span>
  );
}

/** SourceBadge shows where a document came from, linking to the page. */
export function SourceBadge({ doc }: { doc: LibraryDocument }) {
  const st = useLibrarySourcesText();
  const url = (doc as SourcedDocument).source_url;
  if (!url) return null;
  const kind = sourceKindOf(url);
  const safe = /^https?:\/\//i.test(url);
  const label = url.replace(/^https?:\/\/(www\.)?/i, "");
  const body = (
    <>
      <span className="doc-source-kind">{st.badge[kind]}</span>
      <span className="doc-source-url">{label}</span>
    </>
  );
  return safe ? (
    <a className="doc-source" href={url} target="_blank" rel="noopener noreferrer" title={st.openPage}>
      {body}
    </a>
  ) : (
    <span className="doc-source">{body}</span>
  );
}
