import { m } from "motion/react";
import { useCallback, useEffect, useId, useMemo, useRef, useState, type KeyboardEvent } from "react";
import { api, apiCall, type Member } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { cleanTagName, canAddTag, MAX_TAG_NAME, MAX_TAGS_PER_APP, MAX_TAGS_PER_ORBIT, suggest, TAG_COLORS, toggleId, type Author } from "./tagModel";
import { tagErrorCode, tagsApi, type Tag } from "./tagsApi";
import { useTagText, type TagText } from "./tagStrings";
import "./tags.css";

/** The orbit's tags, loaded once per orbit; `reload` after anything changed them. */
export function useOrbitTags(orbitId: string) {
  const [tags, setTags] = useState<Tag[]>([]);
  const [loaded, setLoaded] = useState(false);
  const reload = useCallback(
    () =>
      tagsApi.list(orbitId).then(
        (list) => {
          setTags(list);
          setLoaded(true);
        },
        // A role without access to apps cannot read the list: no tags, no filter.
        () => {
          setTags([]);
          setLoaded(true);
        },
      ),
    [orbitId],
  );
  useEffect(() => {
    setLoaded(false);
    void reload();
  }, [reload]);
  return { tags, loaded, reload };
}

/** The signed-in account's id, read once. */
let meCache: Promise<string> | null = null;
export function useMe(): string {
  const [me, setMe] = useState("");
  useEffect(() => {
    meCache ??= apiCall<{ id?: string; account?: { id: string } }>("GET", "/api/v1/me").then(
      (r) => r.id ?? r.account?.id ?? "",
      () => "",
    );
    void meCache.then(setMe);
  }, []);
  return me;
}

/** The orbit's members, for the author filter and for names; empty when the role cannot read them. */
export function useMembers(orbitId: string): Member[] {
  const [members, setMembers] = useState<Member[]>([]);
  useEffect(() => {
    let live = true;
    api.members(orbitId).then(
      (m) => live && setMembers(m),
      () => live && setMembers([]),
    );
    return () => {
      live = false;
    };
  }, [orbitId]);
  return members;
}

export function TagChip({ tag }: { tag: { name: string; color?: string } }) {
  return (
    <span className="tag-chip" data-color={tag.color || "gray"}>
      {tag.name}
    </span>
  );
}

/** The tags of one app as small chips; `max` folds the rest into "+n". */
export function TagChips({ tags, max = 4 }: { tags: { name: string; color?: string }[]; max?: number }) {
  if (tags.length === 0) return null;
  const rest = tags.length - max;
  return (
    <span className="tag-chips">
      {tags.slice(0, max).map((t) => (
        <TagChip key={t.name} tag={t} />
      ))}
      {rest > 0 && <span className="tag-chip tag-chip-more">+{rest}</span>}
    </span>
  );
}

/** The text of an error from a tag call. */
export function tagError(t: ReturnType<typeof useI18n>["t"], x: TagText, err: unknown): string {
  const code = tagErrorCode(err);
  if (code === "tag_name_taken") return x.nameTaken;
  if (code === "too_many_tags") return x.tooMany;
  return errorText(t, err);
}

/** Closes on Escape and on a press outside the node. */
function useDismiss(open: boolean, close: () => void, node: React.RefObject<HTMLElement | null>) {
  useEffect(() => {
    if (!open) return;
    const away = (e: Event) => {
      if (!node.current?.contains(e.target as Node)) close();
    };
    const key = (e: globalThis.KeyboardEvent) => {
      if (e.key === "Escape") close();
    };
    document.addEventListener("pointerdown", away);
    document.addEventListener("keydown", key);
    return () => {
      document.removeEventListener("pointerdown", away);
      document.removeEventListener("keydown", key);
    };
  }, [open, close, node]);
}

/** A multi-select of tags: an app matches when it has any chosen tag. */
export function TagFilter(props: { tags: Tag[]; chosen: string[]; onChange: (ids: string[]) => void; onManage?: () => void }) {
  const { tags, chosen, onChange, onManage } = props;
  const x = useTagText();
  const [open, setOpen] = useState(false);
  const wrap = useRef<HTMLDivElement>(null);
  const id = useId();
  useDismiss(open, useCallback(() => setOpen(false), []), wrap);

  return (
    <div className="tag-filter" ref={wrap}>
      <button
        type="button"
        className="btn btn-quiet tag-filter-btn"
        aria-expanded={open}
        aria-controls={id}
        title={x.tagFilterHint}
        data-active={chosen.length > 0 || undefined}
        onClick={() => setOpen((v) => !v)}
      >
        {chosen.length ? x.tagFilterN(chosen.length) : x.tagFilter}
      </button>
      {open && (
        <div className="tag-pop" id={id} role="group" aria-label={x.tagFilter}>
          {tags.length === 0 ? (
            <p className="muted tag-pop-empty">{x.tagsNone}</p>
          ) : (
            <ul className="tag-pop-list">
              {tags.map((tg) => (
                <li key={tg.id}>
                  <label className="tag-pop-row">
                    <input type="checkbox" checked={chosen.includes(tg.id)} onChange={() => onChange(toggleId(chosen, tg.id))} />
                    <TagChip tag={tg} />
                  </label>
                </li>
              ))}
            </ul>
          )}
          <div className="tag-pop-foot">
            {chosen.length > 0 && (
              <button type="button" className="btn-text" onClick={() => onChange([])}>
                {x.tagsClear}
              </button>
            )}
            {onManage && (
              <button
                type="button"
                className="btn-text"
                onClick={() => {
                  setOpen(false);
                  onManage();
                }}
              >
                {x.manageTags}
              </button>
            )}
          </div>
        </div>
      )}
    </div>
  );
}

/** Everyone, only mine, or one member. */
export function AuthorFilter(props: { members: Member[]; me: string; value: Author; onChange: (a: Author) => void }) {
  const { members, me, value, onChange } = props;
  const x = useTagText();
  const others = members.filter((mb) => mb.account_id !== me);
  // A link may name someone who is not on the list (or the list is closed to this role).
  const strange = value !== "all" && value !== "me" && !others.some((mb) => mb.account_id === value);
  return (
    <label className="field tag-author">
      <span className="sr-only">{x.authorLabel}</span>
      <select value={value} aria-label={x.authorLabel} onChange={(e) => onChange(e.target.value)}>
        <option value="all">{x.authorAll}</option>
        <option value="me">{x.authorMe}</option>
        {strange && <option value={value}>{value}</option>}
        {others.length > 0 && (
          <optgroup label={x.authorMembers}>
            {others.map((mb) => (
              <option key={mb.account_id} value={mb.account_id}>
                {mb.name || mb.email}
              </option>
            ))}
          </optgroup>
        )}
      </select>
    </label>
  );
}

function Scrim(props: { onClose: () => void; labelledBy: string; children: React.ReactNode; onSubmit?: (e: React.FormEvent<HTMLFormElement>) => void }) {
  const { onClose, labelledBy, children, onSubmit } = props;
  const opener = useRef<Element | null>(document.activeElement);
  useEffect(() => {
    const back = opener.current as HTMLElement | null;
    return () => back?.focus?.();
  }, []);
  useEffect(() => {
    const onKey = (e: globalThis.KeyboardEvent) => {
      if (e.key === "Escape") {
        e.stopPropagation();
        onClose();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose]);
  const motionProps = {
    className: "dlg tag-dlg",
    role: "dialog",
    "aria-modal": true,
    "aria-labelledby": labelledBy,
    initial: { opacity: 0, y: 12 },
    animate: { opacity: 1, y: 0 },
    exit: { opacity: 0, y: 8 },
    transition: { duration: 0.18, ease: "easeOut" as const },
  };
  return (
    <m.div className="dlg-scrim" initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }} transition={{ duration: 0.15 }} onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      {onSubmit ? (
        <m.form {...motionProps} onSubmit={onSubmit} noValidate>
          {children}
        </m.form>
      ) : (
        <m.div {...motionProps}>{children}</m.div>
      )}
    </m.div>
  );
}

/**
 * Edit the tags of one app: type to find a tag or to make a new one (Enter
 * takes the first suggestion). Nothing is saved until "Save".
 */
export function TagEditor(props: {
  orbitId: string;
  app: { id: string; name: string; kind: "assistant" | "flow"; tagIds: string[] };
  tags: Tag[];
  onClose: () => void;
  /** Tags were made or the app's tags were saved. */
  onSaved: (tagIds: string[]) => void;
  onTagsChanged: () => void;
}) {
  const { orbitId, app, tags, onClose, onSaved, onTagsChanged } = props;
  const { t } = useI18n();
  const x = useTagText();
  const [chosen, setChosen] = useState<string[]>(app.tagIds);
  const [known, setKnown] = useState<Tag[]>(tags);
  const [typed, setTyped] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const input = useRef<HTMLInputElement>(null);
  const titleId = useId();
  useEffect(() => input.current?.focus(), []);

  const full = !canAddTag(chosen.length);
  const { matches, create } = useMemo(() => suggest(known, typed, known.length >= MAX_TAGS_PER_ORBIT), [known, typed]);
  const options = matches.filter((tg) => !chosen.includes(tg.id));
  const byId = new Map(known.map((tg) => [tg.id, tg]));

  async function add(tag: Tag) {
    setChosen((c) => (c.includes(tag.id) || !canAddTag(c.length) ? c : [...c, tag.id]));
    setTyped("");
    input.current?.focus();
  }

  async function make(name: string) {
    setBusy(true);
    setError(null);
    try {
      const tag = await tagsApi.create(orbitId, name);
      setKnown((k) => [...k, tag].sort((a, b) => a.name.localeCompare(b.name)));
      onTagsChanged();
      await add(tag);
    } catch (err) {
      setError(tagError(t, x, err));
    } finally {
      setBusy(false);
    }
  }

  function onKey(e: KeyboardEvent<HTMLInputElement>) {
    if (e.key !== "Enter") return;
    e.preventDefault();
    if (full || busy) return;
    const exact = options.find((tg) => cleanTagName(tg.name).toLowerCase() === cleanTagName(typed).toLowerCase());
    // The first suggestion, or a new tag when nothing is close.
    const pick = exact ?? options[0];
    if (pick) void add(pick);
    else if (create) void make(create);
  }

  async function save(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const ids = await tagsApi.setAppTags(orbitId, app.kind, app.id, chosen);
      onSaved(ids);
      onClose();
    } catch (err) {
      setError(tagError(t, x, err));
      setBusy(false);
    }
  }

  return (
    <Scrim onClose={onClose} labelledBy={titleId} onSubmit={save}>
      <h2 id={titleId} className="dlg-title">
        {x.editTitle(app.name)}
      </h2>
      <div className="tag-editor-chosen" aria-live="polite">
        {chosen.length === 0 && <span className="muted">{x.noTagsOnApp}</span>}
        {chosen.map((id) => {
          const tg = byId.get(id);
          return tg ? (
            <span key={id} className="tag-chip tag-chip-edit" data-color={tg.color || "gray"}>
              {tg.name}
              <button type="button" aria-label={x.remove(tg.name)} onClick={() => setChosen((c) => c.filter((v) => v !== id))}>
                ×
              </button>
            </span>
          ) : null;
        })}
      </div>
      <label className="field">
        <span className="sr-only">{x.search}</span>
        <input
          ref={input}
          value={typed}
          maxLength={MAX_TAG_NAME + 8}
          placeholder={x.search}
          disabled={full || busy}
          onChange={(e) => setTyped(e.target.value)}
          onKeyDown={onKey}
          role="combobox"
          aria-expanded={options.length > 0 || create !== null}
          aria-autocomplete="list"
        />
      </label>
      {full && <p className="field-hint">{x.appLimit}</p>}
      {!full && known.length >= MAX_TAGS_PER_ORBIT && <p className="field-hint">{x.orbitFull}</p>}
      {!full && (options.length > 0 || create) && (
        <ul className="tag-suggest" role="listbox">
          {options.slice(0, 8).map((tg) => (
            <li key={tg.id}>
              <button type="button" role="option" aria-selected={false} onClick={() => void add(tg)}>
                <TagChip tag={tg} />
              </button>
            </li>
          ))}
          {create && (
            <li>
              <button type="button" role="option" aria-selected={false} className="tag-suggest-create" disabled={busy} onClick={() => void make(create)}>
                + {x.create(create)}
              </button>
            </li>
          )}
        </ul>
      )}
      <p className="field-hint tag-count">
        {chosen.length} / {MAX_TAGS_PER_APP}
      </p>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <div className="row-actions">
        <button className="btn btn-primary" type="submit" disabled={busy}>
          {x.save}
        </button>
        <button className="btn btn-quiet" type="button" onClick={onClose}>
          {x.cancel}
        </button>
      </div>
    </Scrim>
  );
}

/** Rename, recolour and delete the orbit's tags. */
export function ManageTags(props: { orbitId: string; tags: Tag[]; onClose: () => void; onChanged: () => void }) {
  const { orbitId, tags, onClose, onChanged } = props;
  const { t } = useI18n();
  const x = useTagText();
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const titleId = useId();

  async function run(fn: () => Promise<unknown>) {
    setBusy(true);
    setError(null);
    try {
      await fn();
      onChanged();
    } catch (err) {
      setError(tagError(t, x, err));
      onChanged(); // put the list back as the server has it
    } finally {
      setBusy(false);
    }
  }

  return (
    <Scrim onClose={onClose} labelledBy={titleId}>
      <h2 id={titleId} className="dlg-title">
        {x.manageTags}
      </h2>
      <p className="muted">{x.manageLead}</p>
      {tags.length === 0 ? (
        <p className="muted">{x.manageEmpty}</p>
      ) : (
        <ul className="tag-manage">
          {tags.map((tg) => (
            <ManageRow
              key={`${tg.id}:${tg.name}:${tg.color}`}
              tag={tg}
              busy={busy}
              x={x}
              onRename={(name) => run(() => tagsApi.update(orbitId, tg.id, { name }))}
              onColor={(color) => run(() => tagsApi.update(orbitId, tg.id, { color }))}
              onDelete={() => {
                if (window.confirm(x.confirmDelete(tg.name, tg.apps))) void run(() => tagsApi.remove(orbitId, tg.id));
              }}
            />
          ))}
        </ul>
      )}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <div className="row-actions">
        <button className="btn btn-quiet" type="button" onClick={onClose}>
          {x.close}
        </button>
      </div>
    </Scrim>
  );
}

function ManageRow(props: { tag: Tag; busy: boolean; x: TagText; onRename: (name: string) => void; onColor: (color: string) => void; onDelete: () => void }) {
  const { tag, busy, x, onRename, onColor, onDelete } = props;
  const [name, setName] = useState(tag.name);
  const commit = () => {
    const next = cleanTagName(name);
    if (next && next !== tag.name) onRename(next);
    else setName(tag.name);
  };
  return (
    <li className="tag-manage-row">
      <input
        value={name}
        maxLength={MAX_TAG_NAME}
        aria-label={x.nameLabel}
        disabled={busy}
        onChange={(e) => setName(e.target.value)}
        onBlur={commit}
        onKeyDown={(e) => {
          if (e.key === "Enter") {
            e.preventDefault();
            commit();
          }
        }}
      />
      <span className="tag-swatches" role="radiogroup" aria-label={x.colorLabel}>
        <button type="button" role="radio" aria-checked={!tag.color} aria-label={x.noColor} title={x.noColor} className="tag-swatch" data-color="none" disabled={busy} onClick={() => onColor("")} />
        {TAG_COLORS.map((c) => (
          <button key={c} type="button" role="radio" aria-checked={tag.color === c} aria-label={x.colors[c]} title={x.colors[c]} className="tag-swatch" data-color={c} disabled={busy} onClick={() => onColor(c)} />
        ))}
      </span>
      <span className="muted tag-manage-use">{x.usedBy(tag.apps)}</span>
      <button type="button" className="btn-text tag-manage-del" disabled={busy} onClick={onDelete}>
        {x.delete}
      </button>
    </li>
  );
}

