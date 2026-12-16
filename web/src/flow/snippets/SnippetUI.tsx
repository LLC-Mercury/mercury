import { AnimatePresence, m } from "motion/react";
import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { ApiError, type FlowEdge, type FlowGraph, type FlowKind, type FlowNode, type FlowIssue } from "../../api";
import { errorText } from "../../errors";
import { useI18n } from "../../i18n";
import { systemVarsFor } from "../envModel";
import { outputsOf, type Var } from "../model";
import { Glyph } from "../NodeCard";
import { useFlowText } from "../strings";
import { snippetApi } from "./snippetApi";
import { fragmentInputs, type Snippet, type SnippetInput } from "./snippetModel";
import { useSnippetText } from "./snippetStrings";
import "./snippets.css";

/** The snippets of an orbit, loaded once when the component using it appears. */
export function useSnippets(orbitId: string, reloadKey = 0) {
  const [list, setList] = useState<Snippet[] | null>(null);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    let live = true;
    snippetApi.list(orbitId).then(
      (r) => live && (setList(r), setFailed(false)),
      () => live && setFailed(true),
    );
    return () => {
      live = false;
    };
  }, [orbitId, reloadKey]);
  return { list, setList, failed };
}

/** A shape of the fragment's steps, small: one chip per step. */
export function SnippetSteps({ nodes, limit = 12 }: { nodes: FlowNode[]; limit?: number }) {
  const ft = useFlowText();
  const top = nodes.filter((n) => !n.parent);
  return (
    <ul className="sn-steps" aria-label="steps">
      {top.slice(0, limit).map((n) => (
        <li key={n.id} className="sn-step" data-type={n.type} title={n.title}>
          <span className="node-glyph">
            <Glyph type={n.type} />
          </span>
          <span className="sn-step-name">{n.title || ft.kinds[n.type]?.[0] || n.type}</span>
        </li>
      ))}
      {top.length > limit && <li className="sn-step sn-more">+{top.length - limit}</li>}
    </ul>
  );
}

/** The «Snippets» group of the add-step palette. */
export function SnippetPaletteGroup({ orbitId, onPick }: { orbitId: string; onPick: (s: Snippet) => void }) {
  const x = useSnippetText();
  const { list, failed } = useSnippets(orbitId);
  return (
    <div className="palette-group sn-group">
      <p className="palette-title">{x.group}</p>
      {list === null && !failed && <p className="muted sn-hint">{x.groupLoading}</p>}
      {list?.length === 0 && <p className="muted sn-hint">{x.groupEmpty}</p>}
      {list?.map((s) => (
        <button key={s.id} className="palette-item sn-item" onClick={() => onPick(s)}>
          <span className="node-glyph sn-glyph" aria-hidden="true">
            {s.icon || "▦"}
          </span>
          <span>
            <span className="palette-name">{s.name}</span>
            <span className="muted">{[x.nodes(s.nodes.length), x.inputs(s.inputs.length)].join(", ")}</span>
          </span>
        </button>
      ))}
    </div>
  );
}

/** A sheet over the editor with a title and a form. */
function Sheet({ title, onClose, children }: { title: string; onClose: () => void; children: React.ReactNode }) {
  const x = useSnippetText();
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.stopPropagation();
        onClose();
      }
    };
    window.addEventListener("keydown", onKey, true);
    ref.current?.querySelector<HTMLElement>("input,select,textarea,button.btn-primary")?.focus();
    return () => window.removeEventListener("keydown", onKey, true);
  }, [onClose]);
  return (
    <m.div className="sn-scrim" initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }} transition={{ duration: 0.15 }} onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <m.div ref={ref} className="sn-sheet" role="dialog" aria-modal="true" aria-label={title} initial={{ opacity: 0, y: 12 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: 8 }} transition={{ duration: 0.18, ease: "easeOut" }}>
        <header className="sn-head">
          <h2>{title}</h2>
          <button className="btn-icon" onClick={onClose} aria-label={x.close} type="button">
            <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true">
              <path d="M4 4l10 10M14 4L4 14" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
            </svg>
          </button>
        </header>
        {children}
      </m.div>
    </m.div>
  );
}

/** The server's list of problems with a fragment, as one line each. */
function issueLines(err: unknown): string[] {
  if (err instanceof ApiError && Array.isArray(err.extra?.issues)) {
    return (err.extra.issues as FlowIssue[]).slice(0, 5).map((i) => i.message);
  }
  return [];
}

/** «Save as snippet»: name and description for the selected steps, and the values they read from outside. */
export function SaveSnippetDialog(props: {
  orbitId: string;
  nodes: FlowNode[];
  edges: FlowEdge[];
  onClose: () => void;
  onSaved: (s: Snippet) => void;
}) {
  const { orbitId, nodes, edges, onClose, onSaved } = props;
  const x = useSnippetText();
  const { t } = useI18n();
  const found = useMemo(() => fragmentInputs(nodes), [nodes]);
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [labels, setLabels] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [lines, setLines] = useState<string[]>([]);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    setLines([]);
    try {
      const inputs: SnippetInput[] = found.map((i) => ({ ref: i.ref, label: labels[i.ref]?.trim() || i.ref }));
      const s = await snippetApi.create(orbitId, { name, description, nodes, edges, inputs });
      onSaved(s);
    } catch (err) {
      setError(errorText(t, err));
      setLines(issueLines(err));
      setBusy(false);
    }
  }

  return (
    <Sheet title={x.saveTitle} onClose={onClose}>
      <form className="sn-form" onSubmit={submit} noValidate>
        <p className="muted">{x.saveLead(nodes.filter((n) => !n.parent).length)}</p>
        <SnippetSteps nodes={nodes} />
        <label className="field">
          <span className="field-label">{x.name}</span>
          <input value={name} onChange={(e) => setName(e.target.value)} maxLength={80} required />
        </label>
        <label className="field">
          <span className="field-label">{x.description}</span>
          <textarea value={description} onChange={(e) => setDescription(e.target.value)} maxLength={500} rows={2} placeholder={x.descriptionPlaceholder} />
        </label>
        <div className="sn-inputs">
          <p className="field-label">{x.inputsTitle}</p>
          {found.length === 0 ? (
            <p className="muted">{x.noInputs}</p>
          ) : (
            <>
              <p className="muted">{x.inputsHint}</p>
              <ul>
                {found.map((i) => (
                  <li key={i.ref}>
                    <code>{`{{${i.ref}}}`}</code>
                    <input aria-label={`${x.inputLabel}: ${i.ref}`} value={labels[i.ref] ?? ""} placeholder={i.ref} maxLength={80} onChange={(e) => setLabels({ ...labels, [i.ref]: e.target.value })} />
                  </li>
                ))}
              </ul>
            </>
          )}
        </div>
        <p className="muted sn-note">{x.secretsNote}</p>
        {error && (
          <div className="form-error" role="alert">
            <p>{error}</p>
            {lines.length > 0 && (
              <ul>
                {lines.map((l, k) => (
                  <li key={k}>{l}</li>
                ))}
              </ul>
            )}
          </div>
        )}
        <div className="sn-actions">
          <button className="btn btn-quiet" type="button" onClick={onClose}>
            {x.cancel}
          </button>
          <button className="btn btn-primary" type="submit" disabled={busy || !name.trim()}>
            {busy ? x.saving : x.save}
          </button>
        </div>
      </form>
    </Sheet>
  );
}

/** The values a snippet put after `after` (or at the start of the flow) can read. */
export function scopeVariables(g: FlowGraph, kind: FlowKind, after: FlowNode | undefined, sys: Record<string, string>, env: { name: string; type: string }[] = []): Var[] {
  const out: Var[] = [];
  const add = (n: FlowNode) => {
    for (const o of outputsOf(n)) out.push({ ref: `${n.id}.${o.name}`, node: n.id, nodeTitle: n.title, field: o.name, type: o.type });
  };
  if (after) {
    // Everything that runs before `after`, and `after` itself.
    const byId = new Map(g.nodes.map((n) => [n.id, n]));
    const seen = new Set<string>([after.id]);
    const stack = [after.id];
    while (stack.length) {
      const cur = stack.pop()!;
      for (const e of g.edges) {
        if (e.target === cur && !seen.has(e.source)) {
          seen.add(e.source);
          stack.push(e.source);
        }
      }
    }
    for (const n of g.nodes) if (seen.has(n.id) && byId.has(n.id) && n.type !== "loop") add(n);
  } else {
    for (const n of g.nodes) if (n.type === "start" && !n.parent) add(n);
  }
  for (const s of systemVarsFor(kind)) out.push({ ref: `sys.${s.name}`, node: "sys", nodeTitle: "sys", field: s.name, type: s.type, hint: sys[s.name] });
  for (const v of env) out.push({ ref: `env.${v.name}`, node: "env", nodeTitle: "env", field: v.name, type: v.type === "number" ? "number" : "string" });
  return out;
}

/** «Insert snippet»: for each value the snippet reads from outside, pick a variable of the flow. */
export function InsertSnippetDialog(props: { snippet: Snippet; variables: Var[]; onInsert: (mapping: Record<string, string>) => void; onClose: () => void }) {
  const { snippet, variables, onInsert, onClose } = props;
  const x = useSnippetText();
  // A value the flow already has under the same name is chosen to begin with.
  const [mapping, setMapping] = useState<Record<string, string>>(() => Object.fromEntries(snippet.inputs.map((i) => [i.ref, variables.some((v) => v.ref === i.ref) ? i.ref : ""])));
  const grouped = useMemo(() => {
    const m = new Map<string, Var[]>();
    for (const v of variables) m.set(v.nodeTitle, [...(m.get(v.nodeTitle) ?? []), v]);
    return [...m.entries()];
  }, [variables]);

  return (
    <Sheet title={x.insertTitle(snippet.name)} onClose={onClose}>
      <form
        className="sn-form"
        onSubmit={(e) => {
          e.preventDefault();
          onInsert(mapping);
        }}
      >
        <p className="muted">{x.insertLead}</p>
        <ul className="sn-map">
          {snippet.inputs.map((i) => (
            <li key={i.ref}>
              <span className="sn-map-name">
                <span>{i.label}</span>
                {i.label !== i.ref && <code>{`{{${i.ref}}}`}</code>}
              </span>
              <select aria-label={i.label} value={mapping[i.ref] ?? ""} onChange={(e) => setMapping({ ...mapping, [i.ref]: e.target.value })}>
                <option value="">{x.leave}</option>
                {grouped.map(([title, vars]) => (
                  <optgroup key={title} label={title}>
                    {vars.map((v) => (
                      <option key={v.ref} value={v.ref}>
                        {v.ref}
                      </option>
                    ))}
                  </optgroup>
                ))}
              </select>
            </li>
          ))}
        </ul>
        <div className="sn-actions">
          <button className="btn btn-quiet" type="button" onClick={onClose}>
            {x.cancel}
          </button>
          <button className="btn btn-primary" type="submit">
            {x.insert}
          </button>
        </div>
      </form>
    </Sheet>
  );
}

/** Both dialogs of the editor in one place: it shows whichever is asked for. */
export type SnippetDialog = { kind: "save"; nodes: FlowNode[]; edges: FlowEdge[] } | { kind: "insert"; snippet: Snippet; variables: Var[] } | null;

export function SnippetDialogs(props: {
  orbitId: string;
  dialog: SnippetDialog;
  onClose: () => void;
  onSaved: (s: Snippet) => void;
  onInsert: (s: Snippet, mapping: Record<string, string>) => void;
}) {
  const { orbitId, dialog, onClose, onSaved, onInsert } = props;
  return (
    <AnimatePresence>
      {dialog?.kind === "save" && <SaveSnippetDialog key="save" orbitId={orbitId} nodes={dialog.nodes} edges={dialog.edges} onClose={onClose} onSaved={onSaved} />}
      {dialog?.kind === "insert" && <InsertSnippetDialog key="insert" snippet={dialog.snippet} variables={dialog.variables} onClose={onClose} onInsert={(mp) => onInsert(dialog.snippet, mp)} />}
    </AnimatePresence>
  );
}
