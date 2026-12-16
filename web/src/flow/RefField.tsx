import { createContext, useContext, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { Var } from "./model";
import { useFlowText } from "./strings";

/** The values the open step can reference. */
export const VarsContext = createContext<Var[]>([]);

const refRe = /\{\{\s*[A-Za-z_][\w]*(?:\.[\w]+)*\s*\}\}/g;

/**
 * A text field that knows about {{step.field}} references: they are tinted,
 * and typing {{ opens a list of the values this step can use.
 */
export function RefField(props: {
  label?: string;
  value: string;
  onChange: (v: string) => void;
  rows?: number;
  placeholder?: string;
  mono?: boolean;
  /** One line: Enter does not add a line break. */
  single?: boolean;
  invalid?: boolean;
  hint?: string;
}) {
  const { label, value, onChange, rows = 1, placeholder, mono, single, invalid, hint } = props;
  const ft = useFlowText();
  const vars = useContext(VarsContext);
  const area = useRef<HTMLTextAreaElement>(null);
  const mirror = useRef<HTMLDivElement>(null);
  const [menu, setMenu] = useState<{ from: number; query: string } | null>(null);
  const [active, setActive] = useState(0);
  const listId = useId();
  const fieldId = useId();

  const matches = useMemo(() => {
    if (!menu) return [];
    const q = menu.query.toLowerCase();
    return vars.filter((v) => !q || v.ref.toLowerCase().includes(q) || v.nodeTitle.toLowerCase().includes(q)).slice(0, 40);
  }, [menu, vars]);

  useEffect(() => setActive(0), [menu?.query]);

  // Grow with the text.
  useLayoutEffect(() => {
    const el = area.current;
    if (!el) return;
    el.style.height = "auto";
    el.style.height = `${el.scrollHeight + 2}px`;
  }, [value]);

  const detect = (el: HTMLTextAreaElement) => {
    const before = el.value.slice(0, el.selectionStart);
    const open = before.lastIndexOf("{{");
    if (open >= 0 && !before.slice(open).includes("}}") && /^[\w.]*$/.test(before.slice(open + 2).trim())) {
      setMenu({ from: open, query: before.slice(open + 2).trim() });
    } else setMenu(null);
  };

  const insert = (v: Var) => {
    const el = area.current;
    if (!el) return;
    const caret = el.selectionStart;
    const from = menu ? menu.from : caret;
    // Swallow an already typed closing }} after the caret.
    let to = caret;
    const rest = value.slice(caret);
    const close = rest.match(/^[\w.]*\s*\}\}/);
    if (menu && close) to += close[0].length;
    const text = `{{${v.ref}}}`;
    const next = value.slice(0, from) + text + value.slice(to);
    onChange(next);
    setMenu(null);
    requestAnimationFrame(() => {
      el.focus();
      el.setSelectionRange(from + text.length, from + text.length);
    });
  };

  const parts = useMemo(() => {
    const out: { text: string; ref: boolean; known: boolean }[] = [];
    let last = 0;
    for (const m of value.matchAll(refRe)) {
      if (m.index! > last) out.push({ text: value.slice(last, m.index), ref: false, known: false });
      const ref = m[0].slice(2, -2).trim();
      const known = vars.some((v) => v.ref === ref || ref.startsWith(v.ref + "."));
      out.push({ text: m[0], ref: true, known });
      last = m.index! + m[0].length;
    }
    out.push({ text: value.slice(last) + "\n", ref: false, known: false });
    return out;
  }, [value, vars]);

  const groups = useMemo(() => {
    const g = new Map<string, Var[]>();
    for (const v of matches) {
      const k = v.node === "sys" || v.node === "env" ? v.node : v.nodeTitle || v.node;
      g.set(k, [...(g.get(k) ?? []), v]);
    }
    return [...g.entries()];
  }, [matches]);

  return (
    <div className={`ref-field ${mono ? "is-mono" : ""}`} data-invalid={invalid || undefined}>
      {label && (
        <div className="ref-field-top">
          <label className="field-label" htmlFor={fieldId}>
            {label}
          </label>
          <button
            type="button"
            className="ref-insert"
            title={ft.insertVar}
            aria-label={ft.insertVar}
            onClick={() => {
              const el = area.current;
              if (!el) return;
              el.focus();
              setMenu({ from: el.selectionStart, query: "" });
            }}
          >
            {"{x}"}
          </button>
        </div>
      )}
      <div className="ref-box">
        <div className="ref-mirror" ref={mirror} aria-hidden="true">
          {parts.map((p, i) =>
            p.ref ? (
              <mark key={i} data-known={p.known || undefined}>
                {p.text}
              </mark>
            ) : (
              <span key={i}>{p.text}</span>
            ),
          )}
        </div>
        <textarea
          id={fieldId}
          ref={area}
          rows={rows}
          value={value}
          placeholder={placeholder}
          spellCheck={false}
          aria-invalid={invalid || undefined}
          role="combobox"
          aria-expanded={Boolean(menu)}
          aria-controls={listId}
          aria-autocomplete="list"
          onChange={(e) => {
            const v = single ? e.target.value.replace(/\n/g, "") : e.target.value;
            onChange(v);
            detect(e.target);
          }}
          onScroll={(e) => {
            if (mirror.current) mirror.current.scrollTop = e.currentTarget.scrollTop;
          }}
          onClick={(e) => detect(e.currentTarget)}
          onBlur={() => setTimeout(() => setMenu(null), 150)}
          onKeyDown={(e) => {
            if (menu && matches.length) {
              if (e.key === "ArrowDown") {
                e.preventDefault();
                setActive((a) => (a + 1) % matches.length);
                return;
              }
              if (e.key === "ArrowUp") {
                e.preventDefault();
                setActive((a) => (a - 1 + matches.length) % matches.length);
                return;
              }
              if (e.key === "Enter" || e.key === "Tab") {
                e.preventDefault();
                insert(matches[active]);
                return;
              }
            }
            if (e.key === "Escape" && menu) {
              e.stopPropagation();
              setMenu(null);
            }
            if (single && e.key === "Enter") e.preventDefault();
          }}
        />
      </div>
      {hint && <p className="field-hint">{hint}</p>}
      {menu && (
        <div className="ref-menu" id={listId} role="listbox">
          {matches.length === 0 ? (
            <p className="muted ref-menu-empty">{ft.noVars}</p>
          ) : (
            groups.map(([group, list]) => (
              <div key={group} className="ref-menu-group">
                <p className="ref-menu-title">{group}</p>
                {list.map((v) => {
                  const i = matches.indexOf(v);
                  return (
                    <button
                      key={v.ref}
                      type="button"
                      role="option"
                      aria-selected={i === active}
                      className="ref-option"
                      onMouseDown={(e) => e.preventDefault()}
                      onMouseEnter={() => setActive(i)}
                      onClick={() => insert(v)}
                    >
                      <span className="ref-option-name">{v.field}</span>
                      <span className="ref-option-type">{v.hint ?? v.type}</span>
                    </button>
                  );
                })}
              </div>
            ))
          )}
        </div>
      )}
    </div>
  );
}
