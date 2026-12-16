// The small form of an assistant's variables: shown before the first message
// of the console chat, the comparison and the public page.
import { ApiError } from "../api";
import { FormField } from "../launch/FormFields";
import type { InputField } from "../launch/client";
import { useVarText, type VarText } from "./varStrings";

/** How an assistant declares one {{variable}}; a variable with no declaration is optional text. */
export type VarSpec = {
  name: string;
  label?: string;
  type?: "text" | "paragraph" | "select" | "number";
  required?: boolean;
  default?: string;
  options?: string[];
};

/** Specs for plain names (an old server, or a flow's form). */
export function plainSpecs(names: string[]): VarSpec[] {
  return names.map((name) => ({ name }));
}

/** The values a fresh form starts with: each variable's default. */
export function initialValues(specs: VarSpec[]): Record<string, string> {
  return Object.fromEntries(specs.map((s) => [s.name, s.default ?? ""]));
}

function toField(s: VarSpec): InputField {
  return { name: s.name, label: s.label || s.name, type: s.type ?? "text", required: !!s.required, options: s.options, max_length: 2000 };
}

/** checkVars returns an error per field that cannot be sent; empty when the form is fine. */
export function checkVars(specs: VarSpec[], values: Record<string, string>, x: VarText): Record<string, string> {
  const out: Record<string, string> = {};
  for (const s of specs) {
    const v = (values[s.name] ?? "").trim() || s.default || "";
    if (!v) {
      if (s.required) out[s.name] = x.required;
      continue;
    }
    if (s.type === "select" && !(s.options ?? []).includes(v)) out[s.name] = x.option;
    else if (s.type === "number" && !Number.isFinite(Number(v))) out[s.name] = x.number;
    else if (v.length > 2000) out[s.name] = x.tooLong;
  }
  return out;
}

/** varError reads the field a server answer complains about (missing_variable, invalid_variable). */
export function varError(err: unknown, x: VarText): { field: string; text: string } | null {
  if (!(err instanceof ApiError) || !err.field) return null;
  if (err.code === "missing_variable") return { field: err.field, text: x.required };
  if (err.code === "invalid_variable") return { field: err.field, text: err.message.includes("number") ? x.number : x.option };
  return null;
}

export function VarForm(props: {
  specs: VarSpec[];
  values: Record<string, string>;
  errors: Record<string, string>;
  onChange: (values: Record<string, string>) => void;
}) {
  const { specs, values, errors, onChange } = props;
  const x = useVarText();
  const anyRequired = specs.some((s) => s.required);
  return (
    <fieldset className="chat-inputs var-form">
      <legend className="sr-only">{x.formTitle}</legend>
      {anyRequired && <p className="field-hint var-form-hint">{x.formHint}</p>}
      {specs.map((s) => (
        <FormField
          key={s.name}
          f={toField(s)}
          value={values[s.name] ?? ""}
          bad={false}
          error={errors[s.name]}
          onChange={(v) => onChange({ ...values, [s.name]: String(v) })}
        />
      ))}
    </fieldset>
  );
}
