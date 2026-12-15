// Form fields shared by the public app page, the human step's answer page and the console.
import { useId } from "react";
import { ApiError } from "../api";
import type { Strings } from "../i18n";
import type { InputField } from "./client";

/** inputValue turns what a field holds into the value the API expects; bad JSON throws. */
export function inputValue(f: InputField, raw: unknown): unknown {
  if (f.type === "number") return raw === "" || raw === undefined ? undefined : Number(raw);
  if (f.type === "checkbox") return raw === true || raw === "true" || raw === "1" || raw === "да" || raw === "yes";
  if (f.type === "json") {
    if (typeof raw !== "string" || !raw.trim()) return undefined;
    return JSON.parse(raw);
  }
  return raw ?? "";
}

/** One form field; `error` adds a line under it and marks it invalid. */
export function FormField({ f, value, bad, error, onChange }: { f: InputField; value: unknown; bad: boolean; error?: string; onChange: (v: unknown) => void }) {
  const errId = useId();
  const invalid = bad || Boolean(error);
  const described = error ? errId : undefined;
  const label = (
    <span className="field-label">
      {f.label || f.name}
      {f.required && <span aria-hidden="true"> *</span>}
    </span>
  );
  const note = error ? (
    <span id={errId} className="field-error">
      {error}
    </span>
  ) : null;
  if (f.type === "checkbox") {
    return (
      <>
        <label className="check">
          <input type="checkbox" checked={value === true} aria-invalid={error ? true : undefined} aria-describedby={described} onChange={(e) => onChange(e.target.checked)} />
          {f.label || f.name}
        </label>
        {note}
      </>
    );
  }
  return (
    <label className="field">
      {label}
      {f.type === "select" ? (
        <select value={String(value ?? "")} required={f.required} aria-invalid={error ? true : undefined} aria-describedby={described} onChange={(e) => onChange(e.target.value)}>
          <option value="" />
          {(f.options ?? []).map((o) => (
            <option key={o} value={o}>
              {o}
            </option>
          ))}
        </select>
      ) : f.type === "paragraph" || f.type === "json" ? (
        <textarea
          value={String(value ?? "")}
          rows={f.type === "json" ? 5 : 4}
          required={f.required}
          maxLength={f.max_length || undefined}
          aria-invalid={invalid}
          aria-describedby={described}
          spellCheck={f.type !== "json"}
          onChange={(e) => onChange(e.target.value)}
        />
      ) : (
        <input
          type={f.type === "number" ? "number" : "text"}
          value={String(value ?? "")}
          required={f.required}
          maxLength={f.max_length || undefined}
          aria-invalid={error ? true : undefined}
          aria-describedby={described}
          onChange={(e) => onChange(e.target.value)}
        />
      )}
      {note}
    </label>
  );
}

/** collectValues reads a form the way the API wants it, with a message for each field that is not right. */
export function collectValues(fields: InputField[], raw: Record<string, unknown>, msg: { required: string; badJson: string }) {
  const values: Record<string, unknown> = {};
  const errors: Record<string, string> = {};
  for (const f of fields) {
    let v: unknown;
    try {
      v = inputValue(f, raw[f.name]);
    } catch {
      errors[f.name] = msg.badJson;
      continue;
    }
    // A required checkbox may well be answered "no", so only empty text counts as missing.
    if (f.required && f.type !== "checkbox" && (v === undefined || v === "" || (typeof v === "string" && !v.trim()))) {
      errors[f.name] = msg.required;
      continue;
    }
    if (v !== undefined) values[f.name] = v;
  }
  return { values, errors };
}

/** fieldError picks the field a 422 answer points at ("values.<name>") and says what is wrong. */
export function fieldError(t: Strings, err: unknown): { name: string; text: string } | null {
  if (!(err instanceof ApiError) || err.code !== "validation" || !err.field?.startsWith("values.")) return null;
  const text = (t.reasons as Record<string, string>)[err.reason ?? ""] ?? err.message;
  return { name: err.field.slice("values.".length), text };
}
