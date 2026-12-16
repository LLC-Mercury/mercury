// Where an assistant's editor declares its {{variables}}: the fields people
// fill in before the first message.
import { useId } from "react";
import type { VarSpec } from "./VarForm";
import { useVarText } from "./varStrings";

const variableRe = /\{\{\s*([\p{L}_][\p{L}\p{N}_]{0,39})\s*\}\}/gu;

/** The distinct {{names}} in a prompt, in order. */
export function variablesOf(prompt: string): string[] {
  return [...new Set([...prompt.matchAll(variableRe)].map((m) => m[1]))];
}

/** One spec per placeholder: its declaration, or plain optional text. */
export function specsOf(prompt: string, declared: VarSpec[] | undefined): VarSpec[] {
  const by = new Map((declared ?? []).map((d) => [d.name, d]));
  return variablesOf(prompt).map((name) => by.get(name) ?? { name });
}

/** A declaration with nothing set is not worth saving. */
function trivial(s: VarSpec): boolean {
  return !s.label && !s.required && !s.default && (!s.type || s.type === "text") && !(s.options?.length);
}

export function VarEditor(props: { prompt: string; value: VarSpec[] | undefined; disabled?: boolean; onChange: (v: VarSpec[]) => void }) {
  const { prompt, value, disabled, onChange } = props;
  const x = useVarText();
  const specs = specsOf(prompt, value);
  const id = useId();
  if (specs.length === 0) return null;

  const patch = (name: string, change: Partial<VarSpec>) =>
    onChange(specs.map((s) => (s.name === name ? { ...s, ...change } : s)).filter((s) => !trivial(s)));

  return (
    <fieldset className="var-editor">
      <legend className="field-label">{x.title}</legend>
      <p className="field-hint">{x.hint}</p>
      {specs.map((s) => {
        const type = s.type ?? "text";
        const key = `${id}-${s.name}`;
        return (
          <div key={s.name} className="var-card">
            <div className="var-card-head">
              <code>{s.name}</code>
              <label className="check">
                <input type="checkbox" checked={!!s.required} disabled={disabled} onChange={(e) => patch(s.name, { required: e.target.checked })} />
                {x.isRequired}
              </label>
            </div>
            <div className="var-card-grid">
              <label className="field" htmlFor={`${key}-label`}>
                <span className="field-label">{x.label}</span>
                <input id={`${key}-label`} value={s.label ?? ""} maxLength={80} disabled={disabled} placeholder={s.name} onChange={(e) => patch(s.name, { label: e.target.value })} />
              </label>
              <label className="field" htmlFor={`${key}-type`}>
                <span className="field-label">{x.type}</span>
                <select
                  id={`${key}-type`}
                  value={type}
                  disabled={disabled}
                  onChange={(e) => {
                    const next = e.target.value as VarSpec["type"];
                    patch(s.name, { type: next, options: next === "select" ? (s.options?.length ? s.options : [""]) : undefined, default: "" });
                  }}
                >
                  {Object.entries(x.types).map(([k, label]) => (
                    <option key={k} value={k}>
                      {label}
                    </option>
                  ))}
                </select>
              </label>
              {type === "select" && (
                <label className="field var-card-wide" htmlFor={`${key}-options`}>
                  <span className="field-label">{x.options}</span>
                  <textarea
                    id={`${key}-options`}
                    rows={3}
                    disabled={disabled}
                    value={(s.options ?? []).join("\n")}
                    onChange={(e) => patch(s.name, { options: e.target.value.split("\n"), default: s.default && e.target.value.split("\n").includes(s.default) ? s.default : "" })}
                  />
                </label>
              )}
              <label className="field" htmlFor={`${key}-default`}>
                <span className="field-label">{x.def}</span>
                {type === "select" ? (
                  <select id={`${key}-default`} value={s.default ?? ""} disabled={disabled} onChange={(e) => patch(s.name, { default: e.target.value })}>
                    <option value="" />
                    {(s.options ?? []).filter(Boolean).map((o) => (
                      <option key={o} value={o}>
                        {o}
                      </option>
                    ))}
                  </select>
                ) : (
                  <input
                    id={`${key}-default`}
                    type={type === "number" ? "number" : "text"}
                    value={s.default ?? ""}
                    maxLength={2000}
                    disabled={disabled}
                    onChange={(e) => patch(s.name, { default: e.target.value })}
                  />
                )}
              </label>
            </div>
          </div>
        );
      })}
    </fieldset>
  );
}
