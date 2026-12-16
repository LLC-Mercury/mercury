import { AnimatePresence, m } from "motion/react";
import { useMemo, useRef, useState } from "react";
import type { Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { downloadSnippet, snippetApi } from "../flow/snippets/snippetApi";
import type { Snippet } from "../flow/snippets/snippetModel";
import { useSnippetText } from "../flow/snippets/snippetStrings";
import { SnippetSteps, useSnippets } from "../flow/snippets/SnippetUI";
import "../flow/snippets/snippets.css";

/** The orbit's snippets: saved groups of flow steps. Reached from the Studio at /o/{orbit}/snippets. */
export function SnippetsPage({ orbit }: { orbit: Orbit }) {
  const x = useSnippetText();
  const { t, lang } = useI18n();
  const { list, setList, failed } = useSnippets(orbit.id);
  const [query, setQuery] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const file = useRef<HTMLInputElement>(null);
  const canEdit = orbit.role !== "viewer";
  const when = new Intl.DateTimeFormat(lang, { day: "numeric", month: "short", year: "numeric" });

  const shown = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return list ?? [];
    return (list ?? []).filter((s) => `${s.name} ${s.description}`.toLowerCase().includes(q) || s.nodes.some((n) => n.title.toLowerCase().includes(q)));
  }, [list, query]);

  const replace = (s: Snippet) => setList((cur) => (cur ?? []).map((c) => (c.id === s.id ? s : c)));
  const run = async (fn: () => Promise<void>) => {
    setError(null);
    setNotice(null);
    try {
      await fn();
    } catch (err) {
      setError(errorText(t, err));
    }
  };

  async function importFile(f: File | undefined) {
    if (!f) return;
    await run(async () => {
      let parsed: unknown;
      try {
        parsed = JSON.parse(await f.text());
      } catch {
        setError(x.importFailed);
        return;
      }
      const s = await snippetApi.import(orbit.id, parsed);
      setList((cur) => [s, ...(cur ?? [])]);
      setNotice(x.imported(s.name));
    });
    if (file.current) file.current.value = "";
  }

  return (
    <div className="sn-page">
      <p className="lead section-lead">{x.pageLead}</p>
      {!canEdit && <p className="access-note">{x.viewerNote}</p>}
      <div className="sn-tools">
        <label className="field">
          <span className="sr-only">{x.search}</span>
          <input type="search" value={query} onChange={(e) => setQuery(e.target.value)} placeholder={x.searchPlaceholder} />
        </label>
        {canEdit && (
          <>
            <button className="btn" onClick={() => file.current?.click()}>
              {x.import}
            </button>
            <input ref={file} type="file" accept=".json,application/json" hidden onChange={(e) => importFile(e.target.files?.[0])} />
          </>
        )}
      </div>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {notice && <p role="status">{notice}</p>}
      {failed && <p className="form-error">{x.loadFailed}</p>}
      {list && list.length === 0 && <p className="muted empty-line">{x.empty}</p>}
      {list && list.length > 0 && shown.length === 0 && <p className="muted empty-line">{x.noMatch}</p>}
      <ul className="sn-list">
        <AnimatePresence initial={false}>
          {shown.map((s) => (
            <m.li key={s.id} layout initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }}>
              <SnippetCard
                s={s}
                canEdit={canEdit}
                updated={when.format(new Date(s.updated_at))}
                onPatch={(b) => run(async () => replace(await snippetApi.update(orbit.id, s.id, b)))}
                onDuplicate={() =>
                  run(async () => {
                    const c = await snippetApi.duplicate(orbit.id, s.id);
                    setList((cur) => [c, ...(cur ?? [])]);
                  })
                }
                onExport={() => run(async () => downloadSnippet(await snippetApi.export(orbit.id, s.id)))}
                onRemove={() => {
                  if (!window.confirm(x.removeConfirm(s.name))) return;
                  run(async () => {
                    await snippetApi.remove(orbit.id, s.id);
                    setList((cur) => (cur ?? []).filter((c) => c.id !== s.id));
                  });
                }}
              />
            </m.li>
          ))}
        </AnimatePresence>
      </ul>
    </div>
  );
}

function SnippetCard(props: {
  s: Snippet;
  canEdit: boolean;
  updated: string;
  onPatch: (b: { name?: string; description?: string }) => Promise<void>;
  onDuplicate: () => void;
  onExport: () => void;
  onRemove: () => void;
}) {
  const { s, canEdit, updated, onPatch, onDuplicate, onExport, onRemove } = props;
  const x = useSnippetText();
  const [editing, setEditing] = useState<"name" | "description" | null>(null);
  const [draft, setDraft] = useState("");
  const start = (what: "name" | "description") => {
    setDraft(what === "name" ? s.name : s.description);
    setEditing(what);
  };
  const commit = async () => {
    const what = editing;
    setEditing(null);
    if (!what || draft.trim() === (what === "name" ? s.name : s.description)) return;
    await onPatch({ [what]: draft });
  };
  const onKey = (e: React.KeyboardEvent) => {
    if (e.key === "Enter" && !(e.target instanceof HTMLTextAreaElement && e.shiftKey)) {
      e.preventDefault();
      commit();
    } else if (e.key === "Escape") setEditing(null);
  };
  return (
    <article className="sn-card">
      <div className="sn-card-head">
        <div className="sn-card-title">
          <span className="sn-card-icon" aria-hidden="true">
            {s.icon || "▦"}
          </span>
          {editing === "name" ? (
            <div className="sn-edit">
              <input autoFocus value={draft} maxLength={80} aria-label={x.name} onChange={(e) => setDraft(e.target.value)} onKeyDown={onKey} onBlur={commit} />
            </div>
          ) : (
            <div>
              <h3>{s.name}</h3>
              <span className="muted sn-card-meta">{[x.nodes(s.nodes.length), x.inputs(s.inputs.length), `${x.updated} ${updated}`].join(" · ")}</span>
            </div>
          )}
        </div>
        <div className="sn-card-actions">
          {canEdit && (
            <>
              <button className="btn-text" onClick={() => start("name")}>
                {x.rename}
              </button>
              <button className="btn-text" onClick={() => start("description")}>
                {x.editDescription}
              </button>
              <button className="btn-text" onClick={onDuplicate}>
                {x.duplicate}
              </button>
            </>
          )}
          <button className="btn-text" onClick={onExport}>
            {x.export}
          </button>
          {canEdit && (
            <button className="btn-text" onClick={onRemove}>
              {x.remove}
            </button>
          )}
        </div>
      </div>
      {editing === "description" ? (
        <div className="sn-edit">
          <textarea autoFocus rows={2} value={draft} maxLength={500} aria-label={x.description} onChange={(e) => setDraft(e.target.value)} onKeyDown={onKey} onBlur={commit} />
        </div>
      ) : (
        s.description && <p className="sn-card-desc">{s.description}</p>
      )}
      <SnippetSteps nodes={s.nodes} limit={20} />
      {s.outputs.length > 0 && (
        <p className="muted sn-outputs">
          {x.outputsTitle}: {s.outputs.map((o) => `${o.title || o.node}${o.outputs.length ? ` (${o.outputs.map((v) => v.name).join(", ")})` : ""}`).join("; ")}
        </p>
      )}
    </article>
  );
}
