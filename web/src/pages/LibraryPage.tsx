import { AnimatePresence, m } from "motion/react";
import { useEffect, useRef, useState, type FormEvent } from "react";
import {
  ApiError,
  api,
  streamOrbit,
  type ChunkSettings,
  type Chunk,
  type Library,
  type LibraryDocument,
  type MetadataFilter,
  type Orbit,
  type Passage,
  type Provider,
  type SearchMode,
  type SearchResult,
  type SearchSettings,
} from "../api";
import { codeText, errorText } from "../errors";
import { useI18n, type Strings } from "../i18n";
import {
  EmbeddingPicker,
  LibraryMark,
  embedders,
  chatProviders,
  librarySummary,
  useCatalog,
} from "./Libraries";
import {
  HitMatch,
  ParentPassages,
  PreviewChildren,
  QAImport,
  StructureSettings,
  sameChunks,
  useDocStatusLabel,
  useModeConfirm,
} from "./LibraryStructure";
import { RerankBadge, RerankNote, RerankSettingsEditor, RerankToggle, reranks } from "./LibrarySearchSettings";
import { DocMetadata, MetadataFilterEditor, useMetadataKeys } from "./MetadataFilter";
import { knowledgePath, useTitle } from "../router";
import { KnowledgePipeline } from "./KnowledgePipeline";
import { AppFrame, type AppNavProps } from "../shell/AppNav";
import { useShellText } from "../shell/shellStrings";
import { EmbeddingFallbackPicker, fallbackOf, fallbackToSend } from "./EmbeddingFallback";
import { OCRPicker, ocrFormatsNote, ocrOf, ocrToSend } from "./LibraryOCR";
import { documentErrorCode, reasonSentence } from "./uploadModel";
import { LibrarySources, SourceBadge, SourceFileBadge, isSourced } from "./LibrarySources";

/** A refused file in plain words: the reason alone, without the name of the form field the server named. */
function uploadErrorText(t: Strings, e: unknown): string {
  if (e instanceof ApiError && e.code === "validation" && e.field === "file") {
    const reason = (t.reasons as Record<string, string>)[e.reason ?? ""] ?? e.message;
    const text = reasonSentence(reason);
    if (text) return text;
  }
  return errorText(t, e);
}

const ACCEPT = ".pdf,.docx,.pptx,.xlsx,.html,.htm,.md,.markdown,.txt,.csv";
const ACCEPT_IMAGES = ".png,.jpg,.jpeg,.webp,.gif";
type Pane = "documents" | "pipeline" | "search" | "settings";

export function LibraryPage(props: {
  orbit: Orbit;
  libraryId: string;
  providers: Provider[];
  /** The section, from the URL: absent for the documents, else "search" or "settings". */
  view?: string;
  onClose: () => void;
}) {
  const { orbit, libraryId, providers, view, onClose } = props;
  const { t } = useI18n();
  const [library, setLibrary] = useState<Library | null>(null);
  const [docs, setDocs] = useState<LibraryDocument[]>([]);
  const st = useShellText();
  const pane: Pane = view === "pipeline" || view === "search" || view === "settings" ? view : "documents";
  const [loadError, setLoadError] = useState<string | null>(null);
  const base = knowledgePath(orbit.id, libraryId);
  const sections = [
    { id: "documents", to: base, label: st.secDocs, icon: "file" },
    { id: "pipeline", to: knowledgePath(orbit.id, libraryId, "pipeline"), label: st.secPipeline, icon: "flows" },
    { id: "search", to: knowledgePath(orbit.id, libraryId, "search"), label: st.secSearch, icon: "search" },
    { id: "settings", to: knowledgePath(orbit.id, libraryId, "settings"), label: st.secSettings, icon: "settings" },
  ] as const;
  const label = sections.find((x) => x.id === pane)!.label;
  useTitle(library ? `${label} — ${library.name}` : undefined);
  const navFor = (name?: string): AppNavProps => ({
    back: { to: knowledgePath(orbit.id), label: st.backKnowledge },
    glyph: "libraries",
    name,
    kind: st.kindLibrary,
    sections: [...sections],
    activeId: pane,
    navLabel: st.libNavLabel,
  });
  const refetch = useRef<number | undefined>(undefined);

  const loadLibrary = () =>
    api
      .library(orbit.id, libraryId)
      .then(setLibrary)
      .catch((e) => setLoadError(errorText(t, e)));
  const loadDocs = () =>
    api
      .documents(orbit.id, libraryId)
      .then(setDocs)
      .catch(() => undefined);

  useEffect(() => {
    loadLibrary();
    loadDocs();
    // Counts on the header follow document changes, at most twice a second.
    const soon = () => {
      window.clearTimeout(refetch.current);
      refetch.current = window.setTimeout(loadLibrary, 500);
    };
    const stop = streamOrbit(
      orbit.id,
      (type, data) => {
        if (type === "reset") {
          loadLibrary();
          loadDocs();
          return;
        }
        if (type === "document.updated") {
          const d = data as LibraryDocument;
          if (d.library_id !== libraryId) return;
          setDocs((list) => upsert(list, d));
          soon();
        } else if (type === "document.deleted") {
          const d = data as { id: string; library_id: string };
          if (d.library_id !== libraryId) return;
          setDocs((list) => list.filter((x) => x.id !== d.id));
          soon();
        } else if (type === "library.updated") {
          const l = data as Library;
          if (l.id === libraryId) setLibrary(l);
        } else if (type === "library.deleted") {
          if ((data as { id: string }).id === libraryId) onClose();
        }
      },
      () => undefined,
    );
    return () => {
      stop();
      window.clearTimeout(refetch.current);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id, libraryId]);

  if (loadError && !library) {
    return (
      <AppFrame nav={navFor()}>
        <main className="studio">
          <p className="form-error studio-load-error">{loadError}</p>
          <button className="btn btn-quiet" onClick={onClose}>
            {t.back}
          </button>
        </main>
      </AppFrame>
    );
  }
  if (!library) {
    return (
      <AppFrame nav={navFor()}>
        <main className="studio" aria-busy="true" />
      </AppFrame>
    );
  }

  return (
    <AppFrame nav={navFor(library.name)}>
    <main className="library-page">
      <header className="library-head">
        <div className="library-title">
          <LibraryMark busy={library.pending > 0} />
          <div>
            <h1>{library.name}</h1>
            <p className="muted">{librarySummary(t, library)}</p>
          </div>
        </div>
      </header>
      <section
        className="library-body"
        aria-label={label}
      >
        {pane === "documents" && (
          <LibrarySources orbit={orbit} library={library} docs={docs} onChanged={loadDocs} />
        )}
        {pane === "documents" && (
          <Documents
            orbit={orbit}
            library={library}
            docs={docs}
            onDoc={(d) => setDocs((list) => upsert(list, d))}
            onRemoved={(id) => setDocs((list) => list.filter((x) => x.id !== id))}
          />
        )}
        {pane === "pipeline" && <KnowledgePipeline orbit={orbit} library={library} onChanged={loadDocs} />}
        {pane === "search" && <SearchSandbox orbit={orbit} library={library} />}
        {pane === "settings" && (
          <Settings
            orbit={orbit}
            library={library}
            docs={docs}
            providers={providers}
            onSaved={(l) => {
              setLibrary(l);
              loadDocs();
            }}
            onDeleted={onClose}
          />
        )}
      </section>
    </main>
    </AppFrame>
  );
}

function upsert(list: LibraryDocument[], d: LibraryDocument) {
  const i = list.findIndex((x) => x.id === d.id);
  if (i < 0) return [d, ...list];
  // An action's reply can arrive after the live event of a later change (a
  // fast reindex finishes first): an older state never replaces a newer one.
  if (Date.parse(list[i].updated_at) > Date.parse(d.updated_at)) return list;
  const next = list.slice();
  next[i] = { ...list[i], ...d }; // keeps fields only the list carries (a document's source)
  return next;
}

function useMaxUpload() {
  const [mb, setMb] = useState(15);
  useEffect(() => {
    api
      .meta()
      .then((m) => m.max_upload_mb && setMb(m.max_upload_mb))
      .catch(() => undefined);
  }, []);
  return mb;
}

// --- documents ---

type Upload = { key: string; name: string; progress: number; error?: string };

function Documents(props: {
  orbit: Orbit;
  library: Library;
  docs: LibraryDocument[];
  onDoc: (d: LibraryDocument) => void;
  onRemoved: (id: string) => void;
}) {
  const { orbit, library, docs, onDoc, onRemoved } = props;
  const { t, lang } = useI18n();
  const canEdit = orbit.role !== "viewer";
  const maxMb = useMaxUpload();
  const [uploads, setUploads] = useState<Upload[]>([]);
  const [over, setOver] = useState(false);
  const [open, setOpen] = useState<string | null>(null);
  const input = useRef<HTMLInputElement>(null);

  const patch = (key: string, p: Partial<Upload>) =>
    setUploads((list) => list.map((u) => (u.key === key ? { ...u, ...p } : u)));

  async function send(files: File[]) {
    const items = files.map((f) => ({
      file: f,
      key: `${f.name}-${f.size}-${Math.random().toString(36).slice(2)}`,
    }));
    setUploads((list) => [
      ...list,
      ...items.map((i) => ({ key: i.key, name: i.file.name, progress: 0 })),
    ]);
    // Two at a time: fast on a good line, gentle on a slow one.
    const queue = items.slice();
    const worker = async () => {
      for (let it = queue.shift(); it; it = queue.shift()) {
        const { file, key } = it;
        if (file.size > maxMb * 1024 * 1024) {
          patch(key, { error: t.errors.too_large });
          continue;
        }
        try {
          const d = await api.uploadDocument(orbit.id, library.id, file, (p) =>
            patch(key, { progress: p }),
          );
          onDoc(d);
          setUploads((list) => list.filter((u) => u.key !== key));
        } catch (e) {
          patch(key, { error: uploadErrorText(t, e) });
        }
      }
    };
    await Promise.all([worker(), worker()]);
  }

  return (
    <>
      {canEdit && (
        <div
          className="dropzone"
          data-over={over || undefined}
          onDragOver={(e) => {
            e.preventDefault();
            setOver(true);
          }}
          onDragLeave={() => setOver(false)}
          onDrop={(e) => {
            e.preventDefault();
            setOver(false);
            send(Array.from(e.dataTransfer.files));
          }}
        >
          <p>
            {over ? (
              t.lib.dropHere
            ) : (
              <>
                {t.lib.drop}{" "}
                <button
                  type="button"
                  className="btn-link"
                  onClick={() => input.current?.click()}
                >
                  {t.lib.choose}
                </button>
              </>
            )}
          </p>
          <p className="field-hint">
            {t.lib.formats(maxMb)}
            {library.ocr && ` ${ocrFormatsNote(lang)}`}
          </p>
          <input
            ref={input}
            type="file"
            multiple
            accept={library.ocr ? `${ACCEPT},${ACCEPT_IMAGES}` : ACCEPT}
            hidden
            onChange={(e) => {
              send(Array.from(e.target.files ?? []));
              e.target.value = "";
            }}
          />
        </div>
      )}
      {canEdit && <QAImport orbit={orbit} library={library} onDoc={onDoc} />}

      <ul className="doc-rows">
        <AnimatePresence initial={false}>
          {uploads.map((u) => (
            <m.li
              key={u.key}
              layout
              initial={{ opacity: 0 }}
              animate={{ opacity: 1 }}
              exit={{ opacity: 0 }}
              className="doc-row"
            >
              <FileBadge name={u.name} />
              <div className="doc-main">
                <span className="doc-name">{u.name}</span>
                {u.error ? (
                  <span className="doc-error" role="alert">
                    {u.error}
                  </span>
                ) : (
                  <span className="doc-meta">
                    {t.lib.uploading} {Math.round(u.progress * 100)}%
                  </span>
                )}
              </div>
              {u.error ? (
                <button
                  className="btn-text"
                  onClick={() =>
                    setUploads((list) => list.filter((x) => x.key !== u.key))
                  }
                >
                  {t.lib.dismissUpload}
                </button>
              ) : (
                <span className="phase-track" aria-hidden="true">
                  <span className="phase">
                    <m.span
                      className="phase-fill"
                      animate={{ scaleX: u.progress }}
                      transition={{ duration: 0.2 }}
                    />
                  </span>
                </span>
              )}
            </m.li>
          ))}
          {docs.map((d) => (
            <m.li
              key={d.id}
              layout="position"
              initial={{ opacity: 0 }}
              animate={{ opacity: 1 }}
              exit={{ opacity: 0 }}
            >
              <DocRow
                orbit={orbit}
                library={library}
                doc={d}
                open={open === d.id}
                onToggle={() => setOpen((o) => (o === d.id ? null : d.id))}
                onDoc={onDoc}
                onRemoved={onRemoved}
              />
            </m.li>
          ))}
        </AnimatePresence>
      </ul>
      {docs.length === 0 && uploads.length === 0 && (
        <p className="muted empty-line">{t.lib.noDocs}</p>
      )}
    </>
  );
}

function FileBadge({ name }: { name: string }) {
  const ext = (name.split(".").pop() ?? "").slice(0, 4).toUpperCase();
  return (
    <span className="file-badge" data-ext={ext.toLowerCase()} aria-hidden="true">
      {ext}
    </span>
  );
}

const PHASE: Record<string, number> = {
  queued: -1,
  parsing: 0,
  chunking: 1,
  generating: 1,
  recognizing: 0,
  embedding: 2,
};

/** Shows where a document is in parse → cut → embed, with live progress on the last step. */
function PhaseTrack({ doc, semantic }: { doc: LibraryDocument; semantic: boolean }) {
  const { t } = useI18n();
  const statusLabel = useDocStatusLabel();
  const at = PHASE[doc.status] ?? 3;
  const phases = semantic ? t.lib.phases : t.lib.phases.slice(0, 2);
  return (
    <span className="phase-track" role="img" aria-label={statusLabel(doc)}>
      {phases.map((label, i) => {
        const fill =
          i < at ? 1 : i === at && (i === 2 || doc.status === "generating" || doc.status === "recognizing") && doc.passages > 0 ? doc.done / doc.passages : 0;
        return (
          <span
            key={label}
            className="phase"
            data-active={i === at || undefined}
            title={label}
          >
            <m.span
              className="phase-fill"
              initial={false}
              animate={{ scaleX: fill }}
              transition={{ type: "spring", stiffness: 120, damping: 24 }}
            />
          </span>
        );
      })}
    </span>
  );
}

function DocRow(props: {
  orbit: Orbit;
  library: Library;
  doc: LibraryDocument;
  open: boolean;
  onToggle: () => void;
  onDoc: (d: LibraryDocument) => void;
  onRemoved: (id: string) => void;
}) {
  const { orbit, library, doc, open, onToggle, onDoc, onRemoved } = props;
  const { t } = useI18n();
  const canEdit = orbit.role !== "viewer";
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const indexing = ["queued", "parsing", "chunking", "generating", "recognizing", "embedding"].includes(doc.status);
  const statusLabel = useDocStatusLabel();
  const semantic = Boolean(library.embedding_model);

  async function act(action: "pause" | "resume" | "reindex" | "enable" | "disable") {
    setBusy(true);
    setError(null);
    try {
      onDoc(await api.documentAction(orbit.id, library.id, doc.id, action));
    } catch (e) {
      setError(errorText(t, e));
    } finally {
      setBusy(false);
    }
  }
  async function remove() {
    if (!window.confirm(t.lib.removeConfirm(doc.name))) return;
    setBusy(true);
    try {
      await api.deleteDocument(orbit.id, library.id, doc.id);
      onRemoved(doc.id);
    } catch (e) {
      setError(errorText(t, e));
      setBusy(false);
    }
  }

  const meta: string[] = [formatSize(doc.size)];
  if (doc.pages > 1) meta.push(t.lib.pages(doc.pages));
  if (doc.empty_pages > 0 && doc.pages > 1) meta.push(t.lib.emptyPages(doc.empty_pages));
  if (doc.status === "ready") meta.push(t.lib.passages(doc.passages));
  if (!doc.enabled) meta.push(t.lib.off);
  const [code, detail] = splitError(doc.error);

  return (
    <div className="doc-item" data-off={!doc.enabled || undefined}>
      <div className="doc-row">
        {isSourced(doc) ? <SourceFileBadge doc={doc} /> : <FileBadge name={doc.name} />}
        <div className="doc-main">
          <span className="doc-name">{doc.name}</span>
          <span className="doc-meta">{meta.join(", ")}</span>
          <SourceBadge doc={doc} />
          {doc.status === "error" && (
            <span className="doc-error">{codeText(t, documentErrorCode(code, doc.name), detail)}</span>
          )}
          {error && (
            <span className="doc-error" role="alert">
              {error}
            </span>
          )}
        </div>
        <div className="doc-state">
          {indexing ? (
            <>
              <PhaseTrack doc={doc} semantic={semantic} />
              <span className="doc-status">
                {doc.status === "embedding" && doc.passages > 0
                  ? `${t.lib.status.embedding}, ${t.lib.progress(doc.done, doc.passages)}`
                  : statusLabel(doc)}
              </span>
            </>
          ) : (
            <span className="doc-status" data-status={doc.status}>
              {statusLabel(doc)}
            </span>
          )}
        </div>
      </div>
      <div className="doc-actions">
        {doc.status === "ready" && (
          <button className="btn-text" onClick={onToggle} aria-expanded={open}>
            {open ? t.lib.closePassages : t.lib.showPassages}
          </button>
        )}
        {canEdit && indexing && (
          <button className="btn-text" disabled={busy} onClick={() => act("pause")}>
            {t.lib.pause}
          </button>
        )}
        {canEdit && doc.status === "paused" && (
          <button className="btn-text" disabled={busy} onClick={() => act("resume")}>
            {t.lib.resume}
          </button>
        )}
        {canEdit && (doc.status === "ready" || doc.status === "error") && (
          <button className="btn-text" disabled={busy} onClick={() => act("reindex")}>
            {t.lib.reindex}
          </button>
        )}
        {canEdit && doc.status === "ready" && (
          <button
            className="btn-text"
            disabled={busy}
            onClick={() => act(doc.enabled ? "disable" : "enable")}
          >
            {doc.enabled ? t.lib.disable : t.lib.enable}
          </button>
        )}
        {canEdit && (
          <button className="btn-text danger-text" disabled={busy} onClick={remove}>
            {t.lib.remove}
          </button>
        )}
      </div>
      <DocMetadata orbitId={orbit.id} libraryId={library.id} doc={doc} canEdit={canEdit} onDoc={onDoc} />
      <AnimatePresence initial={false}>
        {open && (
          <m.div
            className="passages"
            initial={{ height: 0, opacity: 0 }}
            animate={{ height: "auto", opacity: 1 }}
            exit={{ height: 0, opacity: 0 }}
            transition={{ duration: 0.22 }}
          >
            <Passages orbit={orbit} library={library} doc={doc} />
          </m.div>
        )}
      </AnimatePresence>
    </div>
  );
}

function splitError(e?: string): [string, string] {
  if (!e) return ["unknown", ""];
  const i = e.indexOf(": ");
  return i < 0 ? [e, ""] : [e.slice(0, i), e.slice(i + 2)];
}

function formatSize(n: number) {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${Math.round(n / 1024)} KB`;
  return `${(n / 1024 / 1024).toFixed(1)} MB`;
}

function Passages(props: { orbit: Orbit; library: Library; doc: LibraryDocument }) {
  const { orbit, library, doc } = props;
  const { t } = useI18n();
  const [items, setItems] = useState<Passage[]>([]);
  const [total, setTotal] = useState(0);
  const [error, setError] = useState<string | null>(null);

  const load = (offset: number) =>
    api
      .passages(orbit.id, library.id, doc.id, offset)
      .then((r) => {
        setItems((list) => (offset === 0 ? r.data : [...list, ...r.data]));
        setTotal(r.total);
      })
      .catch((e) => setError(errorText(t, e)));

  useEffect(() => {
    load(0);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [doc.id, doc.updated_at]);

  if (items[0]?.parent_id) {
    return (
      <ParentPassages
        orbit={orbit}
        library={library}
        doc={doc}
        renderChild={(p, onSaved) => (
          <PassageItem key={p.id} orbit={orbit} library={library} doc={doc} passage={p} onSaved={onSaved} />
        )}
      />
    );
  }
  return (
    <>
      {error && <p className="form-error">{error}</p>}
      <ol className="passage-list">
        {items.map((p) => (
          <PassageItem
            key={p.id}
            orbit={orbit}
            library={library}
            doc={doc}
            passage={p}
            onSaved={(np) =>
              setItems((list) => list.map((x) => (x.id === np.id ? np : x)))
            }
          />
        ))}
      </ol>
      {items.length < total && (
        <button className="btn btn-quiet" onClick={() => load(items.length)}>
          {t.lib.more}
        </button>
      )}
    </>
  );
}

function PassageItem(props: {
  orbit: Orbit;
  library: Library;
  doc: LibraryDocument;
  passage: Passage;
  onSaved: (p: Passage) => void;
}) {
  const { orbit, library, doc, passage: p, onSaved } = props;
  const { t } = useI18n();
  const canEdit = orbit.role !== "viewer";
  const [editing, setEditing] = useState(false);
  const [text, setText] = useState(p.content);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function save(body: { content?: string; enabled?: boolean }) {
    setBusy(true);
    setError(null);
    try {
      onSaved(await api.updatePassage(orbit.id, library.id, doc.id, p.id, body));
      setEditing(false);
    } catch (e) {
      setError(errorText(t, e));
    } finally {
      setBusy(false);
    }
  }

  const meta = [`#${p.position + 1}`];
  if (p.page > 0 && doc.pages > 1) meta.push(t.lib.page(p.page));
  meta.push(`${p.tokens} tok`);
  if (p.hits > 0) meta.push(t.lib.hits(p.hits));
  if (p.edited) meta.push(t.lib.edited);

  return (
    <li className="passage" data-off={!p.enabled || undefined}>
      <div className="passage-head">
        <span className="muted">{meta.join(", ")}</span>
        {canEdit && !editing && (
          <span className="passage-tools">
            <button className="btn-text" onClick={() => setEditing(true)}>
              {t.lib.edit}
            </button>
            <button
              className="btn-text"
              disabled={busy}
              onClick={() => save({ enabled: !p.enabled })}
            >
              {p.enabled ? t.lib.disable : t.lib.enable}
            </button>
          </span>
        )}
      </div>
      {editing ? (
        <div className="passage-edit">
          <textarea
            value={text}
            rows={Math.min(14, Math.max(4, Math.ceil(text.length / 80)))}
            onChange={(e) => setText(e.target.value)}
          />
          <div className="row-actions">
            <button
              className="btn btn-primary"
              disabled={busy || !text.trim()}
              onClick={() => save({ content: text })}
            >
              {t.lib.save}
            </button>
            <button
              className="btn btn-quiet"
              onClick={() => {
                setText(p.content);
                setEditing(false);
              }}
            >
              {t.cancel}
            </button>
          </div>
        </div>
      ) : (
        <p className="passage-text">{p.content}</p>
      )}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
    </li>
  );
}

// --- search sandbox ---

function SearchSandbox({ orbit, library }: { orbit: Orbit; library: Library }) {
  const { t } = useI18n();
  const semantic = Boolean(library.embedding_model);
  const [query, setQuery] = useState("");
  const [mode, setMode] = useState<SearchMode>(semantic ? library.search.mode : "keyword");
  const [res, setRes] = useState<SearchResult | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [filter, setFilter] = useState<MetadataFilter | undefined>();
  const [rerank, setRerank] = useState(true);
  const metaKeys = useMetadataKeys(orbit.id, [library.id]);

  async function run(e: FormEvent) {
    e.preventDefault();
    if (!query.trim()) return;
    setBusy(true);
    setError(null);
    try {
      setRes(await api.search(orbit.id, library.id, { query, mode, filter, rerank: reranks(library) ? rerank : undefined }));
    } catch (err) {
      setError(errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  const modes: SearchMode[] = semantic ? ["hybrid", "vector", "keyword"] : ["keyword"];
  return (
    <div className="sandbox">
      <form className="sandbox-form" onSubmit={run}>
        <input
          value={query}
          maxLength={2000}
          onChange={(e) => setQuery(e.target.value)}
          placeholder={t.lib.searchPlaceholder}
          aria-label={t.lib.searchPlaceholder}
        />
        <button className="btn btn-primary" disabled={busy || !query.trim()}>
          {t.lib.searchButton}
        </button>
      </form>
      {modes.length > 1 && (
        <div className="mode-switch sandbox-modes" role="radiogroup">
          {modes.map((md) => (
            <button
              key={md}
              role="radio"
              aria-checked={mode === md}
              onClick={() => setMode(md)}
            >
              {mode === md && <m.span className="mode-pill" layoutId="search-mode-pill" />}
              <span>{t.lib.modes[md]}</span>
            </button>
          ))}
        </div>
      )}
      <RerankToggle library={library} value={rerank} onChange={setRerank} />
      <MetadataFilterEditor value={filter} onChange={setFilter} keys={metaKeys} />
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {res && (
        <div className="sandbox-results" aria-live="polite">
          <p className="muted">
            {t.lib.passages(res.hits.length)}, {t.lib.searchTook(res.took_ms)}
            {res.partial && !res.rerank_error && `. ${t.lib.partial}`}
          </p>
          <RerankNote result={res} />
          {res.hits.length === 0 && <p>{t.lib.searchEmpty}</p>}
          <ol className="hit-list">
            {res.hits.map((h, i) => (
              <m.li
                key={h.passage_id}
                className="hit"
                initial={{ opacity: 0, y: 4 }}
                animate={{ opacity: 1, y: 0 }}
                transition={{ delay: i * 0.04 }}
              >
                <div className="hit-head">
                  <span className="hit-source">
                    {h.document_name}
                    {h.page > 0 && `, ${t.lib.page(h.page)}`}
                  </span>
                  <ScoreBar score={h.score} meaning={h.meaning} words={h.words} mode={mode} />
                </div>
                <RerankBadge hit={h} place={i + 1} />
                <p className="passage-text">{h.content}</p>
                <HitMatch text={h.match} />
              </m.li>
            ))}
          </ol>
        </div>
      )}
    </div>
  );
}

function ScoreBar(props: { score: number; meaning: number; words: number; mode: SearchMode }) {
  const { t } = useI18n();
  const { score, meaning, words, mode } = props;
  const detail =
    mode === "hybrid"
      ? ` (${t.lib.scoreMeaning} ${meaning.toFixed(2)}, ${t.lib.scoreWords} ${words.toFixed(2)})`
      : "";
  return (
    <span className="score" title={`${t.lib.score} ${score.toFixed(3)}${detail}`}>
      <span className="score-bar" aria-hidden="true">
        <m.span
          className="score-fill"
          initial={{ scaleX: 0 }}
          animate={{ scaleX: Math.min(1, score) }}
          transition={{ type: "spring", stiffness: 140, damping: 22 }}
        />
      </span>
      <span className="score-num">{score.toFixed(2)}</span>
    </span>
  );
}

// --- settings ---

function Settings(props: {
  orbit: Orbit;
  library: Library;
  docs: LibraryDocument[];
  providers: Provider[];
  onSaved: (l: Library) => void;
  onDeleted: () => void;
}) {
  const { orbit, library, docs, providers, onSaved, onDeleted } = props;
  const { t } = useI18n();
  const catalog = useCatalog();
  const canEdit = orbit.role !== "viewer";
  const [name, setName] = useState(library.name);
  const [description, setDescription] = useState(library.description);
  const [emb, setEmb] = useState({
    credential_id: library.credential_id,
    embedding_model: library.embedding_model,
  });
  const [fallback, setFallback] = useState(fallbackOf(library));
  const [ocr, setOcr] = useState(ocrOf(library));
  const [chunks, setChunks] = useState<ChunkSettings>(library.chunks);
  const [search, setSearch] = useState<SearchSettings>(library.search);
  const [state, setState] = useState<{ kind: "idle" | "saving" | "saved" } | { kind: "error"; text: string }>({
    kind: "idle",
  });
  const confirmMode = useModeConfirm();
  const reindex =
    emb.credential_id !== library.credential_id ||
    emb.embedding_model !== library.embedding_model ||
    !sameChunks(chunks, library.chunks);
  const semantic = Boolean(emb.embedding_model);

  async function save(e: FormEvent) {
    e.preventDefault();
    if (!confirmMode(chunks, library.chunks, docs.length > 0)) return;
    setState({ kind: "saving" });
    try {
      onSaved(
        await api.updateLibrary(orbit.id, library.id, {
          name,
          description,
          ...emb,
          embedding_fallback: fallbackToSend(fallback, Boolean(emb.credential_id)),
          ocr: ocrToSend(ocr),
          chunks,
          search: semantic ? search : { ...search, mode: "keyword" },
        }),
      );
      setState({ kind: "saved" });
    } catch (err) {
      setState({ kind: "error", text: errorText(t, err) });
    }
  }
  async function remove() {
    if (!window.confirm(t.lib.removeLibConfirm(library.name))) return;
    try {
      await api.deleteLibrary(orbit.id, library.id);
      onDeleted();
    } catch (err) {
      setState({ kind: "error", text: errorText(t, err) });
    }
  }

  return (
    <form className="library-settings" onSubmit={save} noValidate>
      <fieldset disabled={!canEdit}>
        <label className="field">
          <span className="field-label">{t.lib.name}</span>
          <input value={name} maxLength={80} onChange={(e) => setName(e.target.value)} />
        </label>
        <label className="field">
          <span className="field-label">{t.tools.description}</span>
          <textarea
            rows={2}
            maxLength={500}
            value={description}
            onChange={(e) => setDescription(e.target.value)}
          />
        </label>

        <EmbeddingPicker
          providers={embedders(providers, catalog)}
          catalog={catalog}
          value={emb}
          onChange={setEmb}
        />
        <EmbeddingFallbackPicker
          providers={embedders(providers, catalog)}
          catalog={catalog}
          primary={emb}
          value={fallback}
          onChange={setFallback}
        />
        <OCRPicker orbitId={orbit.id} providers={chatProviders(providers, catalog)} value={ocr} onChange={setOcr} />
        {library.dims > 0 && !reindex && (
          <p className="field-hint">{t.lib.dims(library.dims)}</p>
        )}

        <h3>{t.lib.chunking}</h3>
        <p className="field-hint">{t.lib.chunkingHint}</p>
        <StructureSettings
          orbitId={orbit.id}
          providers={providers}
          value={chunks}
          saved={library.chunks}
          hasDocs={docs.length > 0}
          onChange={setChunks}
        />
        <div className="field-pair">
          <label className="field">
            <span className="field-label">{t.lib.maxTokens}</span>
            <input
              type="number"
              min={50}
              max={2000}
              step={50}
              value={chunks.max_tokens}
              onChange={(e) => setChunks({ ...chunks, max_tokens: Number(e.target.value) })}
            />
          </label>
          <label className="field">
            <span className="field-label">{t.lib.overlap}</span>
            <input
              type="number"
              min={0}
              max={Math.floor(chunks.max_tokens / 2)}
              step={10}
              value={chunks.overlap}
              onChange={(e) => setChunks({ ...chunks, overlap: Number(e.target.value) })}
            />
            <span className="field-hint">{t.lib.overlapHint}</span>
          </label>
        </div>
        <label className="field">
          <span className="field-label">{t.lib.separator}</span>
          <input
            value={chunks.separator}
            maxLength={20}
            onChange={(e) => setChunks({ ...chunks, separator: e.target.value })}
          />
          <span className="field-hint">{t.lib.separatorHint}</span>
        </label>
        <label className="check">
          <input
            type="checkbox"
            checked={chunks.remove_links}
            onChange={(e) => setChunks({ ...chunks, remove_links: e.target.checked })}
          />
          {t.lib.removeLinks}
        </label>
        <ChunkPreview orbit={orbit} library={library} docs={docs} settings={chunks} />

        <h3>{t.lib.searchDefaults}</h3>
        <div className="field-pair">
          {semantic && (
            <label className="field">
              <span className="field-label">{t.lib.mode}</span>
              <select
                value={search.mode}
                onChange={(e) => setSearch({ ...search, mode: e.target.value as SearchMode })}
              >
                {(["hybrid", "vector", "keyword"] as SearchMode[]).map((md) => (
                  <option key={md} value={md}>
                    {t.lib.modes[md]}
                  </option>
                ))}
              </select>
            </label>
          )}
          <label className="field">
            <span className="field-label">{t.lib.topK}</span>
            <input
              type="number"
              min={1}
              max={20}
              value={search.top_k}
              onChange={(e) => setSearch({ ...search, top_k: Number(e.target.value) })}
            />
          </label>
        </div>
        {semantic && search.mode === "hybrid" && (
          <Range
            label={t.lib.weight}
            value={search.weight}
            onChange={(v) => setSearch({ ...search, weight: v })}
          />
        )}
        <Range
          label={t.lib.minScore}
          hint={t.lib.minScoreHint}
          value={search.min_score}
          onChange={(v) => setSearch({ ...search, min_score: v })}
        />
        <RerankSettingsEditor
          orbitId={orbit.id}
          providers={providers}
          value={search.rerank}
          onChange={(rerank) => setSearch({ ...search, rerank })}
        />

        {reindex && docs.length > 0 && <p className="nudge-text">{t.lib.reindexWarn}</p>}
        <div className="row-actions">
          <button className="btn btn-primary" disabled={state.kind === "saving" || !name.trim()}>
            {t.lib.save}
          </button>
          {state.kind === "saved" && <span className="form-ok">{t.lib.saved}</span>}
        </div>
        {state.kind === "error" && (
          <p className="form-error" role="alert">
            {state.text}
          </p>
        )}
        <div className="danger-zone">
          <button type="button" className="btn btn-quiet danger-text" onClick={remove}>
            {t.lib.deleteLibrary}
          </button>
        </div>
      </fieldset>
    </form>
  );
}

function Range(props: { label: string; hint?: string; value: number; onChange: (v: number) => void }) {
  return (
    <label className="field">
      <span className="field-label">
        {props.label}: {props.value.toFixed(2)}
      </span>
      <input
        type="range"
        min={0}
        max={1}
        step={0.05}
        value={props.value}
        onChange={(e) => props.onChange(Number(e.target.value))}
      />
      {props.hint && <span className="field-hint">{props.hint}</span>}
    </label>
  );
}

function ChunkPreview(props: {
  orbit: Orbit;
  library: Library;
  docs: LibraryDocument[];
  settings: ChunkSettings;
}) {
  const { orbit, library, docs, settings } = props;
  const { t } = useI18n();
  const usable = docs.filter((d) => d.status !== "error");
  const [docId, setDocId] = useState(usable[0]?.id ?? "");
  const [chunks, setChunks] = useState<Chunk[] | null>(null);
  const [total, setTotal] = useState(0);
  const [error, setError] = useState<string | null>(null);
  if (usable.length === 0) return null;

  async function preview() {
    setError(null);
    try {
      const r = await api.previewChunks(orbit.id, library.id, docId || usable[0].id, settings);
      setChunks(r.data);
      setTotal(r.total);
    } catch (e) {
      setError(errorText(t, e));
    }
  }

  return (
    <div className="chunk-preview">
      <div className="field-pair">
        <label className="field">
          <span className="field-label">{t.lib.previewOf}</span>
          <select value={docId} onChange={(e) => setDocId(e.target.value)}>
            {usable.map((d) => (
              <option key={d.id} value={d.id}>
                {d.name}
              </option>
            ))}
          </select>
        </label>
        <button type="button" className="btn btn-quiet" onClick={preview}>
          {t.lib.preview}
        </button>
      </div>
      {error && <p className="form-error">{error}</p>}
      {chunks && (
        <>
          <p className="muted">{t.lib.previewTotal(total)}</p>
          <ol className="passage-list">
            {chunks.map((c, i) => (
              <m.li
                key={i}
                className="passage"
                initial={{ opacity: 0, x: -6 }}
                animate={{ opacity: 1, x: 0 }}
                transition={{ delay: Math.min(i, 12) * 0.03 }}
              >
                <div className="passage-head">
                  <span className="muted">
                    #{i + 1}, {c.tokens} tok
                  </span>
                </div>
                <p className="passage-text">{c.content}</p>
                <PreviewChildren chunks={c.children} />
              </m.li>
            ))}
          </ol>
        </>
      )}
    </div>
  );
}
