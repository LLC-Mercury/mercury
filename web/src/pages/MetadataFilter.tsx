import { AnimatePresence, m } from "motion/react";
import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import {
  api,
  type FilterCond,
  type FilterOp,
  type LibraryDocument,
  type MetaValue,
  type MetadataFilter,
  type MetadataKey,
} from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { useLibrarySearchText } from "./librarySearchStrings";
import "./library-search.css";

const KEY_RE = /^[a-z][a-z0-9_]{0,39}$/;
const RESERVED = ["source", "url", "title", "ocr", "ocr_model"];
const BUILTIN: MetadataKey[] = [
  { key: "document_name", type: "string", count: 0, examples: [], builtin: true },
  { key: "uploaded_at", type: "number", count: 0, examples: [], builtin: true },
  { key: "document_id", type: "string", count: 0, examples: [], builtin: true },
];
const OPS: FilterOp[] = ["eq", "ne", "in", "not_in", "contains", "gt", "gte", "lt", "lte", "exists", "not_exists"];
const unary = (op: FilterOp) => op === "exists" || op === "not_exists";
const listOp = (op: FilterOp) => op === "in" || op === "not_in";

/** The metadata keys of some libraries, merged, built-in keys first. */
export function useMetadataKeys(orbitId: string, libraryIds: string[]): MetadataKey[] {
  const [keys, setKeys] = useState<MetadataKey[]>(BUILTIN);
  const ids = libraryIds.join(",");
  useEffect(() => {
    if (!ids) {
      setKeys(BUILTIN);
      return;
    }
    let live = true;
    Promise.all(ids.split(",").map((id) => api.metadataKeys(orbitId, id).catch(() => [] as MetadataKey[]))).then(
      (lists) => live && setKeys(mergeKeys(lists.flat())),
    );
    return () => {
      live = false;
    };
  }, [orbitId, ids]);
  return keys;
}

function mergeKeys(list: MetadataKey[]): MetadataKey[] {
  const by = new Map<string, MetadataKey>();
  for (const k of [...BUILTIN, ...list]) {
    const old = by.get(k.key);
    if (!old) {
      by.set(k.key, { ...k, examples: [...k.examples] });
      continue;
    }
    old.count += k.count;
    if (old.type !== k.type) old.type = "mixed";
    for (const e of k.examples) if (old.examples.length < 5 && !old.examples.includes(e)) old.examples.push(e);
  }
  return [...by.values()];
}

type Row = { id: number; key: string; op: FilterOp; text: string };

let nextRow = 1;

function rowsOf(f?: MetadataFilter): { rows: Row[]; any: boolean } {
  const any = Boolean(f?.any?.length);
  const conds = (any ? f?.any : f?.all) ?? [];
  return {
    any,
    rows: conds.map((c) => ({
      id: nextRow++,
      key: c.key,
      op: c.op,
      text: Array.isArray(c.value) ? c.value.join(", ") : c.value === undefined ? "" : String(c.value),
    })),
  };
}

function filterOf(rows: Row[], any: boolean, templated: boolean): MetadataFilter | undefined {
  const conds: FilterCond[] = [];
  for (const r of rows) {
    if (!KEY_RE.test(r.key)) continue;
    if (unary(r.op)) {
      conds.push({ key: r.key, op: r.op });
      continue;
    }
    const text = r.text.trim();
    if (!text) continue;
    if (listOp(r.op) && !templated) {
      const list = text
        .split(",")
        .map((x) => x.trim())
        .filter(Boolean);
      if (list.length) conds.push({ key: r.key, op: r.op, value: list });
      continue;
    }
    conds.push({ key: r.key, op: r.op, value: templated ? r.text : text });
  }
  if (conds.length === 0) return undefined;
  return any ? { any: conds } : { all: conds };
}

/**
 * Edits a metadata filter. Text values are sent as typed: the server matches
 * "2024" with a stored number too. With `templated`, values may hold
 * {{references}} and `valueInput` draws the value field (a flow step).
 */
export function MetadataFilterEditor(props: {
  value?: MetadataFilter;
  onChange: (f: MetadataFilter | undefined) => void;
  keys: MetadataKey[];
  templated?: boolean;
  valueInput?: (value: string, onChange: (v: string) => void, label: string) => ReactNode;
  /** Without the heading and hint, for tight panels. */
  bare?: boolean;
  /** Shown under the conditions, e.g. how references work. */
  hint?: string;
}) {
  const { value, onChange, keys, templated = false, valueInput, bare, hint } = props;
  const st = useLibrarySearchText();
  const listId = useId();
  const [state, setState] = useState(() => rowsOf(value));
  const sent = useRef(JSON.stringify(value ?? null));

  // A different filter from outside (another step selected, a reload) replaces the rows.
  useEffect(() => {
    const now = JSON.stringify(value ?? null);
    if (now !== sent.current) {
      sent.current = now;
      setState(rowsOf(value));
    }
  }, [value]);

  const update = (rows: Row[], any = state.any) => {
    setState({ rows, any });
    const f = filterOf(rows, any, templated);
    sent.current = JSON.stringify(f ?? null);
    onChange(f);
  };
  const patch = (id: number, p: Partial<Row>) => update(state.rows.map((r) => (r.id === id ? { ...r, ...p } : r)));
  const userKeys = keys.filter((k) => !k.builtin);

  return (
    <div className="meta-filter">
      {!bare && (
        <>
          <span className="field-label">{st.filter}</span>
          <span className="field-hint">{st.filterHint}</span>
        </>
      )}
      {state.rows.length > 1 && (
        <div className="segmented meta-filter-join" role="radiogroup" aria-label={st.filter}>
          {([false, true] as const).map((any) => (
            <button
              key={String(any)}
              type="button"
              role="radio"
              aria-checked={state.any === any}
              onClick={() => update(state.rows, any)}
            >
              {any ? st.filterAny : st.filterAll}
            </button>
          ))}
        </div>
      )}
      <datalist id={listId}>
        {keys.map((k) => (
          <option key={k.key} value={k.key}>
            {k.builtin ? st.builtinKeys[k.key] : k.examples.slice(0, 3).map(String).join(", ")}
          </option>
        ))}
      </datalist>
      <ul className="meta-filter-rows">
        <AnimatePresence initial={false}>
          {state.rows.map((r) => {
            const known = keys.find((k) => k.key === r.key);
            const badKey = r.key !== "" && !KEY_RE.test(r.key);
            return (
              <m.li
                key={r.id}
                className="meta-filter-row"
                layout="position"
                initial={{ opacity: 0, y: -4 }}
                animate={{ opacity: 1, y: 0 }}
                exit={{ opacity: 0, height: 0 }}
                transition={{ duration: 0.16 }}
              >
                <input
                  className="meta-input mono"
                  list={listId}
                  value={r.key}
                  placeholder={st.filterKey}
                  aria-label={st.filterKey}
                  aria-invalid={badKey || undefined}
                  title={badKey ? st.metadataBadKey : undefined}
                  maxLength={40}
                  onChange={(e) => patch(r.id, { key: e.target.value.trim() })}
                />
                <select
                  className="meta-input"
                  value={r.op}
                  aria-label={st.filterOp}
                  onChange={(e) => patch(r.id, { op: e.target.value as FilterOp })}
                >
                  {OPS.map((op) => (
                    <option key={op} value={op}>
                      {st.ops[op]}
                    </option>
                  ))}
                </select>
                {unary(r.op) ? (
                  <span />
                ) : valueInput ? (
                  <div className="meta-value-slot">
                    {valueInput(r.text, (text) => patch(r.id, { text }), st.filterValue)}
                  </div>
                ) : (
                  <ValueInput
                    value={r.text}
                    examples={known?.examples ?? []}
                    placeholder={listOp(r.op) ? st.filterListHint : st.filterValue}
                    label={st.filterValue}
                    onChange={(text) => patch(r.id, { text })}
                  />
                )}
                <button
                  type="button"
                  className="btn-icon meta-remove"
                  aria-label={st.remove}
                  title={st.remove}
                  onClick={() => update(state.rows.filter((x) => x.id !== r.id))}
                >
                  ×
                </button>
              </m.li>
            );
          })}
        </AnimatePresence>
      </ul>
      {state.rows.length > 0 && userKeys.length === 0 && <span className="field-hint">{st.filterNoKeys}</span>}
      {state.rows.length > 0 && hint && <span className="field-hint">{hint}</span>}
      {state.rows.length < 20 && (
        <button
          type="button"
          className="btn-text meta-add"
          onClick={() =>
            update([...state.rows, { id: nextRow++, key: userKeys[0]?.key ?? "", op: "eq", text: "" }])
          }
        >
          + {st.filterAdd}
        </button>
      )}
    </div>
  );
}

function ValueInput(props: {
  value: string;
  examples: MetaValue[];
  placeholder: string;
  label: string;
  onChange: (v: string) => void;
}) {
  const id = useId();
  return (
    <>
      <input
        className="meta-input"
        list={props.examples.length ? id : undefined}
        value={props.value}
        placeholder={props.placeholder}
        aria-label={props.label}
        maxLength={500}
        onChange={(e) => props.onChange(e.target.value)}
      />
      {props.examples.length > 0 && (
        <datalist id={id}>
          {props.examples.map((e) => (
            <option key={String(e)} value={String(e)} />
          ))}
        </datalist>
      )}
    </>
  );
}

// --- document metadata ---

type Kind = "text" | "number" | "boolean";
type MetaRow = { id: number; key: string; text: string };

/** Reads a typed value back: numbers and true/false become typed values. */
function infer(text: string): { kind: Kind; value: MetaValue } {
  const t = text.trim();
  if (t === "true" || t === "false") return { kind: "boolean", value: t === "true" };
  if (t !== "" && /^-?(0|[1-9]\d*)([.,]\d+)?$/.test(t)) return { kind: "number", value: Number(t.replace(",", ".")) };
  return { kind: "text", value: text };
}

/** A document's metadata: a summary line, and an editor for editors. */
export function DocMetadata(props: {
  orbitId: string;
  libraryId: string;
  doc: LibraryDocument;
  canEdit: boolean;
  onDoc: (d: LibraryDocument) => void;
}) {
  const { orbitId, libraryId, doc, canEdit, onDoc } = props;
  const st = useLibrarySearchText();
  const { t } = useI18n();
  const meta = doc.metadata ?? {};
  const entries = Object.entries(meta);
  const reserved = entries.filter(([k]) => RESERVED.includes(k));
  const [open, setOpen] = useState(false);
  const [rows, setRows] = useState<MetaRow[]>([]);
  const [state, setState] = useState<{ kind: "idle" | "saving" | "saved" } | { kind: "error"; text: string }>({
    kind: "idle",
  });

  const start = () => {
    setRows(
      entries
        .filter(([k]) => !RESERVED.includes(k))
        .map(([key, v]) => ({ id: nextRow++, key, text: String(v) })),
    );
    setState({ kind: "idle" });
    setOpen(true);
  };

  const problems = rows.map((r, i) => {
    if (!KEY_RE.test(r.key)) return st.metadataBadKey;
    if (RESERVED.includes(r.key)) return st.metadataReserved;
    if (BUILTIN.some((b) => b.key === r.key)) return st.metadataBuiltin;
    if (rows.findIndex((x) => x.key === r.key) !== i) return st.metadataDupKey;
    return null;
  });
  const ok = problems.every((p) => p === null) && rows.length <= 30;

  async function save() {
    setState({ kind: "saving" });
    const metadata: Record<string, MetaValue> = {};
    for (const r of rows) metadata[r.key] = infer(r.text).value;
    try {
      onDoc(await api.updateDocument(orbitId, libraryId, doc.id, { metadata }));
      setState({ kind: "saved" });
      setOpen(false);
    } catch (e) {
      setState({ kind: "error", text: errorText(t, e) });
    }
  }

  if (entries.length === 0 && !canEdit) return null;
  return (
    <div className="doc-metadata">
      {!open && (
        <div className="meta-chips">
          {entries.map(([k, v]) => (
            <span
              key={k}
              className="meta-chip"
              data-reserved={RESERVED.includes(k) || undefined}
              title={RESERVED.includes(k) ? st.metadataFromSource : undefined}
            >
              <span className="mono">{k}</span> {String(v)}
            </span>
          ))}
          {canEdit && (
            <button type="button" className="btn-text meta-open" onClick={start}>
              {entries.length ? st.metadataEdit : `+ ${st.metadata}`}
            </button>
          )}
          {state.kind === "saved" && <span className="form-ok">{st.metadataSaved}</span>}
        </div>
      )}
      <AnimatePresence initial={false}>
        {open && (
          <m.div
            className="meta-editor"
            initial={{ height: 0, opacity: 0 }}
            animate={{ height: "auto", opacity: 1 }}
            exit={{ height: 0, opacity: 0 }}
            transition={{ duration: 0.2 }}
          >
            <p className="field-hint">{st.metadataHint}</p>
            {reserved.length > 0 && (
              <div className="meta-chips">
                {reserved.map(([k, v]) => (
                  <span key={k} className="meta-chip" data-reserved title={st.metadataFromSource}>
                    <span className="mono">{k}</span> {String(v)}
                  </span>
                ))}
              </div>
            )}
            <ul className="meta-filter-rows">
              {rows.map((r, i) => {
                const kind = infer(r.text).kind;
                return (
                  <li key={r.id} className="meta-row">
                    <input
                      className="meta-input mono"
                      value={r.key}
                      maxLength={40}
                      placeholder={st.metadataKey}
                      aria-label={st.metadataKey}
                      aria-invalid={(r.key !== "" && problems[i] !== null) || undefined}
                      title={problems[i] ?? undefined}
                      onChange={(e) =>
                        setRows(rows.map((x) => (x.id === r.id ? { ...x, key: e.target.value.trim() } : x)))
                      }
                    />
                    <input
                      className="meta-input"
                      value={r.text}
                      maxLength={500}
                      placeholder={st.metadataValue}
                      aria-label={st.metadataValue}
                      onChange={(e) => setRows(rows.map((x) => (x.id === r.id ? { ...x, text: e.target.value } : x)))}
                    />
                    <span className="meta-type" data-kind={kind}>
                      {st.types[kind]}
                    </span>
                    <button
                      type="button"
                      className="btn-icon meta-remove"
                      aria-label={st.remove}
                      title={st.remove}
                      onClick={() => setRows(rows.filter((x) => x.id !== r.id))}
                    >
                      ×
                    </button>
                  </li>
                );
              })}
            </ul>
            {rows.length === 0 && <p className="muted">{st.metadataEmpty}</p>}
            <div className="row-actions">
              {rows.length < 30 && (
                <button
                  type="button"
                  className="btn-text meta-add"
                  onClick={() => setRows([...rows, { id: nextRow++, key: "", text: "" }])}
                >
                  + {st.metadataAdd}
                </button>
              )}
              <span className="meta-spacer" />
              <button type="button" className="btn btn-quiet" onClick={() => setOpen(false)}>
                {t.cancel}
              </button>
              <button
                type="button"
                className="btn btn-primary"
                disabled={!ok || state.kind === "saving"}
                onClick={save}
              >
                {st.metadataSave}
              </button>
            </div>
            {state.kind === "error" && (
              <p className="form-error" role="alert">
                {state.text}
              </p>
            )}
          </m.div>
        )}
      </AnimatePresence>
    </div>
  );
}
