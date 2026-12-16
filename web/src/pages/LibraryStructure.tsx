import { AnimatePresence, m } from "motion/react";
import { useEffect, useRef, useState, type ReactNode } from "react";
import {
  ApiError,
  api,
  currentToken,
  readResponse,
  refresh,
  request,
  type Chunk,
  type ChunkSettings,
  type Library,
  type LibraryDocument,
  type Orbit,
  type ParentSettings,
  type Passage,
  type Provider,
  type QASettings,
  type StructureMode,
} from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { ModelPicker } from "./ModelPicker";
import { useOCRText } from "./LibraryOCR";
import { useLibraryStructureText } from "./libraryStructureStrings";
import "./library-structure.css";

// --- settings model ---

const DEFAULT_PARENT: ParentSettings = { by: "paragraph", max_tokens: 1500, separator: "" };
const DEFAULT_QA: QASettings = { credential_id: "", model: "", language: "auto", per_chunk: 5 };
/** Children are searched, so they are smaller than plain passages. */
const CHILD_TOKENS = 200;

const modeOf = (c: ChunkSettings): StructureMode => c.mode ?? "plain";

/**
 * structured is chunk settings as the server keeps them: only the current
 * mode's part, defaults filled in, keys in the server's order (so two
 * settings compare equal as JSON exactly when the server sees no change).
 */
export function structured(c: ChunkSettings): ChunkSettings {
  const mode = modeOf(c);
  const base: ChunkSettings = {
    mode,
    max_tokens: c.max_tokens,
    overlap: c.overlap,
    separator: c.separator,
    remove_links: c.remove_links,
  };
  if (mode === "parent_child") {
    const p = { ...DEFAULT_PARENT, ...c.parent };
    base.parent = { by: p.by, max_tokens: p.max_tokens, separator: p.separator };
  } else if (mode === "qa") {
    const q = { ...DEFAULT_QA, ...c.qa };
    base.qa = { credential_id: q.credential_id, model: q.model, language: q.language, per_chunk: q.per_chunk };
  }
  return base;
}

/** sameChunks reports whether saving a would leave the documents as cut by b. */
export const sameChunks = (a: ChunkSettings, b: ChunkSettings) =>
  JSON.stringify(structured(a)) === JSON.stringify(structured(b));

/** useModeConfirm asks before a save that changes the mode of a base with documents. */
export function useModeConfirm() {
  const st = useLibraryStructureText();
  return (next: ChunkSettings, saved: ChunkSettings, hasDocs: boolean) =>
    !hasDocs || modeOf(next) === modeOf(saved) || window.confirm(st.modeConfirm);
}

// --- api ---

export type ParentPassage = {
  id: number;
  position: number;
  page: number;
  content: string;
  tokens: number;
  children: number;
  first_child: number;
};

const docPath = (orbitId: string, libId: string, docId: string) =>
  `/api/v1/orbits/${orbitId}/libraries/${libId}/documents/${docId}`;

const structureApi = {
  parents: (orbitId: string, libId: string, docId: string, offset: number, limit = 20) =>
    request<{ data: ParentPassage[]; total: number }>(
      "GET",
      `${docPath(orbitId, libId, docId)}/parents?offset=${offset}&limit=${limit}`,
    ),
  updateParent: (orbitId: string, libId: string, docId: string, id: number, content: string) =>
    request<ParentPassage>("PATCH", `${docPath(orbitId, libId, docId)}/parents/${id}`, { content }),
  async importQA(orbitId: string, libId: string, file: File): Promise<LibraryDocument> {
    const send = () => {
      const form = new FormData();
      form.append("file", file, file.name);
      const token = currentToken();
      return fetch(`/api/v1/orbits/${orbitId}/libraries/${libId}/qa-import`, {
        method: "POST",
        headers: token ? { Authorization: `Bearer ${token}` } : {},
        body: form,
        credentials: "same-origin",
      });
    };
    let res = await send();
    if (res.status === 401 && currentToken() !== null && (await refresh())) res = await send();
    return readResponse<LibraryDocument>(res);
  },
};

// --- settings ---

/** Mode of the base (plain, parent-child, question-answer) and its own settings. */
export function StructureSettings(props: {
  orbitId: string;
  providers: Provider[];
  value: ChunkSettings;
  saved: ChunkSettings;
  hasDocs: boolean;
  onChange: (c: ChunkSettings) => void;
}) {
  const { orbitId, providers, value, saved, hasDocs, onChange } = props;
  const st = useLibraryStructureText();
  const mode = modeOf(value);
  const parent = { ...DEFAULT_PARENT, ...value.parent };
  const qa = { ...DEFAULT_QA, ...value.qa };

  function setMode(next: StructureMode) {
    if (next === mode) return;
    const c: ChunkSettings = { ...value, mode: next };
    if (next === "parent_child") {
      c.parent = saved.parent ?? DEFAULT_PARENT;
      c.max_tokens = modeOf(saved) === "parent_child" ? saved.max_tokens : CHILD_TOKENS;
      c.overlap = Math.min(c.overlap, Math.floor(c.max_tokens / 2));
    } else if (mode === "parent_child") {
      // Back from small children: the size people had, or the usual one.
      c.max_tokens = modeOf(saved) === "parent_child" ? 400 : saved.max_tokens;
    }
    if (next === "qa") c.qa = saved.qa ?? DEFAULT_QA;
    onChange(structured(c));
  }
  const setParent = (p: Partial<ParentSettings>) => onChange({ ...value, parent: { ...parent, ...p } });
  const setQA = (q: Partial<QASettings>) => onChange({ ...value, qa: { ...qa, ...q } });

  const modes: StructureMode[] = ["plain", "parent_child", "qa"];
  return (
    <div className="lib-structure">
      <div className="field">
        <span className="field-label">{st.structure}</span>
        <div className="segmented" role="radiogroup" aria-label={st.structure}>
          {modes.map((md) => (
            <button key={md} type="button" role="radio" aria-checked={mode === md} onClick={() => setMode(md)}>
              {st.modes[md]}
            </button>
          ))}
        </div>
        <AnimatePresence mode="wait" initial={false}>
          <m.span
            key={mode}
            className="field-hint"
            initial={{ opacity: 0, y: -2 }}
            animate={{ opacity: 1, y: 0 }}
            exit={{ opacity: 0 }}
            transition={{ duration: 0.15 }}
          >
            {st.modeHint[mode]}
          </m.span>
        </AnimatePresence>
      </div>
      {hasDocs && mode !== modeOf(saved) && <p className="nudge-text">{st.modeChanged}</p>}

      {mode === "parent_child" && (
        <div className="lib-structure-group">
          <div className="field">
            <span className="field-label">{st.parentBy}</span>
            <div className="segmented" role="radiogroup" aria-label={st.parentBy}>
              {(["paragraph", "whole"] as const).map((by) => (
                <button
                  key={by}
                  type="button"
                  role="radio"
                  aria-checked={parent.by === by}
                  onClick={() => setParent({ by })}
                >
                  {st.parentByOptions[by]}
                </button>
              ))}
            </div>
            <span className="field-hint">{st.parentByHint[parent.by]}</span>
          </div>
          <div className="field-pair">
            <label className="field">
              <span className="field-label">{st.parentMax}</span>
              <input
                type="number"
                min={300}
                max={4000}
                step={100}
                value={parent.max_tokens}
                onChange={(e) => setParent({ max_tokens: Number(e.target.value) })}
              />
            </label>
            <label className="field">
              <span className="field-label">{st.parentSeparator}</span>
              <input
                value={parent.separator}
                maxLength={20}
                onChange={(e) => setParent({ separator: e.target.value })}
              />
              <span className="field-hint">{st.parentSeparatorHint}</span>
            </label>
          </div>
          <p className="field-hint">{st.childHint}</p>
        </div>
      )}

      {mode === "qa" && (
        <div className="lib-structure-group">
          <span className="field-label">{st.qaModel}</span>
          <ModelPicker
            orbitId={orbitId}
            providers={providers}
            credentialId={qa.credential_id}
            model={qa.model}
            onChange={(credential_id, model) => setQA({ credential_id, model })}
          />
          <div className="field-pair">
            <label className="field">
              <span className="field-label">{st.qaLanguage}</span>
              <select
                value={qa.language}
                onChange={(e) => setQA({ language: e.target.value as QASettings["language"] })}
              >
                {(["auto", "ru", "en"] as const).map((l) => (
                  <option key={l} value={l}>
                    {st.qaLanguages[l]}
                  </option>
                ))}
              </select>
            </label>
            <label className="field">
              <span className="field-label">{st.qaPerChunk}</span>
              <input
                type="number"
                min={1}
                max={10}
                value={qa.per_chunk}
                onChange={(e) => setQA({ per_chunk: Number(e.target.value) })}
              />
            </label>
          </div>
          <p className="nudge-text">{st.qaCost}</p>
          <p className="field-hint">{st.qaPreview}</p>
        </div>
      )}
    </div>
  );
}

/** The children of a parent in the chunking preview. */
export function PreviewChildren({ chunks }: { chunks?: Chunk[] }) {
  const st = useLibraryStructureText();
  if (!chunks || chunks.length === 0) return null;
  return (
    <details className="preview-children">
      <summary>{st.children(chunks.length)}</summary>
      <ol>
        {chunks.map((c, i) => (
          <li key={i}>
            <span className="muted">
              #{i + 1}, {c.tokens} tok
            </span>
            <p className="passage-text">{c.content}</p>
          </li>
        ))}
      </ol>
    </details>
  );
}

/** The child passage that matched, under a hit whose text is its parent. */
export function HitMatch({ text }: { text?: string }) {
  const st = useLibraryStructureText();
  if (!text) return null;
  return (
    <p className="hit-match">
      <span className="hit-match-label">{st.match}:</span> {text}
    </p>
  );
}

// --- documents ---

/** useDocStatusLabel names a document's status, with progress while questions are written. */
export function useDocStatusLabel() {
  const { t } = useI18n();
  const st = useLibraryStructureText();
  const ocr = useOCRText();
  return (doc: LibraryDocument) =>
    doc.status === "recognizing"
      ? doc.passages > 0
        ? ocr.progress(doc.done, doc.passages)
        : ocr.recognizing
      : doc.status === "generating"
      ? doc.passages > 0
        ? st.generatingProgress(doc.done, doc.passages)
        : st.generating
      : t.lib.status[doc.status];
}

/** Imports a CSV of question-answer pairs as one document. */
export function QAImport(props: { orbit: Orbit; library: Library; onDoc: (d: LibraryDocument) => void }) {
  const { orbit, library, onDoc } = props;
  const { t } = useI18n();
  const st = useLibraryStructureText();
  const input = useRef<HTMLInputElement>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function send(file: File) {
    setBusy(true);
    setError(null);
    try {
      onDoc(await structureApi.importQA(orbit.id, library.id, file));
    } catch (e) {
      if (e instanceof ApiError && e.field === "file" && e.reason && st.importErrors[e.reason]) {
        const row = /row (\d+)/.exec(e.message);
        setError(
          `${st.importFailed}: ${st.importErrors[e.reason]}${row ? ` (${st.importRow(Number(row[1]))})` : ""}.`,
        );
      } else {
        setError(errorText(t, e));
      }
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="qa-import">
      <button
        type="button"
        className="btn-text"
        disabled={busy}
        title={st.importHint}
        onClick={() => input.current?.click()}
      >
        {busy ? st.importing : st.importQA}
      </button>
      <input
        ref={input}
        type="file"
        accept=".csv,text/csv"
        hidden
        onChange={(e) => {
          const f = e.target.files?.[0];
          e.target.value = "";
          if (f) send(f);
        }}
      />
      {error && (
        <span className="doc-error" role="alert">
          {error}
        </span>
      )}
    </div>
  );
}

// --- passages ---

/**
 * ParentPassages lists a document's parents; each opens onto its children,
 * which render as ordinary passages (renderChild).
 */
export function ParentPassages(props: {
  orbit: Orbit;
  library: Library;
  doc: LibraryDocument;
  renderChild: (p: Passage, onSaved: (p: Passage) => void) => ReactNode;
}) {
  const { orbit, library, doc, renderChild } = props;
  const { t } = useI18n();
  const [items, setItems] = useState<ParentPassage[]>([]);
  const [total, setTotal] = useState(0);
  const [error, setError] = useState<string | null>(null);

  const load = (offset: number) =>
    structureApi
      .parents(orbit.id, library.id, doc.id, offset)
      .then((r) => {
        setItems((list) => (offset === 0 ? r.data : [...list, ...r.data]));
        setTotal(r.total);
      })
      .catch((e) => setError(errorText(t, e)));

  useEffect(() => {
    load(0);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [doc.id, doc.updated_at]);

  return (
    <>
      {error && <p className="form-error">{error}</p>}
      <ol className="passage-list">
        {items.map((p) => (
          <ParentItem
            key={p.id}
            orbit={orbit}
            library={library}
            doc={doc}
            parent={p}
            renderChild={renderChild}
            onSaved={(np) => setItems((list) => list.map((x) => (x.id === np.id ? np : x)))}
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

function ParentItem(props: {
  orbit: Orbit;
  library: Library;
  doc: LibraryDocument;
  parent: ParentPassage;
  renderChild: (p: Passage, onSaved: (p: Passage) => void) => ReactNode;
  onSaved: (p: ParentPassage) => void;
}) {
  const { orbit, library, doc, parent: p, renderChild, onSaved } = props;
  const { t } = useI18n();
  const st = useLibraryStructureText();
  const canEdit = orbit.role !== "viewer";
  const [editing, setEditing] = useState(false);
  const [text, setText] = useState(p.content);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [open, setOpen] = useState(false);
  const [children, setChildren] = useState<Passage[] | null>(null);

  async function save() {
    setBusy(true);
    setError(null);
    try {
      onSaved(await structureApi.updateParent(orbit.id, library.id, doc.id, p.id, text));
      setEditing(false);
    } catch (e) {
      setError(errorText(t, e));
    } finally {
      setBusy(false);
    }
  }

  // Children sit together in passage order, starting at first_child.
  async function loadChildren(from: number) {
    try {
      const left = p.children - from;
      const r = await api.passages(orbit.id, library.id, doc.id, p.first_child + from, Math.min(left, 100));
      const mine = r.data.filter((c) => c.parent_id === p.id);
      setChildren((list) => (from === 0 ? mine : [...(list ?? []), ...mine]));
    } catch (e) {
      setError(errorText(t, e));
    }
  }
  function toggle() {
    if (!open && children === null) loadChildren(0);
    setOpen(!open);
  }

  const meta = [`#${p.position + 1}`];
  if (p.page > 0 && doc.pages > 1) meta.push(t.lib.page(p.page));
  meta.push(`${p.tokens} tok`);
  meta.push(st.children(p.children));

  return (
    <li className="passage parent-passage">
      <div className="passage-head">
        <span className="muted">{meta.join(", ")}</span>
        {canEdit && !editing && (
          <span className="passage-tools">
            <button className="btn-text" onClick={() => setEditing(true)}>
              {t.lib.edit}
            </button>
          </span>
        )}
      </div>
      {editing ? (
        <div className="passage-edit">
          <textarea
            value={text}
            rows={Math.min(16, Math.max(4, Math.ceil(text.length / 80)))}
            onChange={(e) => setText(e.target.value)}
          />
          <span className="field-hint">{st.parentEditHint}</span>
          <div className="row-actions">
            <button className="btn btn-primary" disabled={busy || !text.trim()} onClick={save}>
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
      {p.children > 0 && (
        <button className="btn-text parent-toggle" aria-expanded={open} onClick={toggle}>
          {open ? st.hideChildren : st.showChildren(p.children)}
        </button>
      )}
      <AnimatePresence initial={false}>
        {open && children && (
          <m.ol
            className="passage-list parent-children"
            initial={{ height: 0, opacity: 0 }}
            animate={{ height: "auto", opacity: 1 }}
            exit={{ height: 0, opacity: 0 }}
            transition={{ duration: 0.2 }}
          >
            {children.map((c) =>
              renderChild(c, (nc) => setChildren((list) => (list ?? []).map((x) => (x.id === nc.id ? nc : x)))),
            )}
            {children.length < p.children && (
              <li>
                <button className="btn btn-quiet" onClick={() => loadChildren(children.length)}>
                  {t.lib.more}
                </button>
              </li>
            )}
          </m.ol>
        )}
      </AnimatePresence>
    </li>
  );
}
