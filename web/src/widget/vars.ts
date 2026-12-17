// The prompt variables of an assistant, as the widget asks for them before the first message.
// Plain functions, no framework: the widget script stays small and these are tested on their own.

export type VarSpec = { name: string; label?: string; type?: "text" | "paragraph" | "select" | "number"; required?: boolean; default?: string; options?: string[] };

/** The specs from the page info: the declared ones, else the plain names (an optional text each). */
export function specsOf(info: { variable_specs?: VarSpec[] | null; variables?: string[] | null }): VarSpec[] {
  if (info.variable_specs?.length) return info.variable_specs;
  return (info.variables ?? []).map((name) => ({ name }));
}

/** What a fresh form starts with: each variable's default. */
export function initial(specs: VarSpec[]): Record<string, string> {
  return Object.fromEntries(specs.map((s) => [s.name, s.default ?? ""]));
}

export type VarWords = { required: string; number: string; option: string };

/** The fields that cannot be sent yet, with the reason; empty when the form is fine. */
export function problems(specs: VarSpec[], values: Record<string, string>, w: VarWords): Record<string, string> {
  const out: Record<string, string> = {};
  for (const s of specs) {
    const v = (values[s.name] ?? "").trim() || s.default || "";
    if (!v) {
      if (s.required) out[s.name] = w.required;
    } else if (s.type === "number" && !Number.isFinite(Number(v))) out[s.name] = w.number;
    else if (s.type === "select" && !(s.options ?? []).includes(v)) out[s.name] = w.option;
  }
  return out;
}

/** The values to send: trimmed, defaults filled in, empty ones left out. */
export function toInputs(specs: VarSpec[], values: Record<string, string>): Record<string, string> {
  const out: Record<string, string> = {};
  for (const s of specs) {
    const v = (values[s.name] ?? "").trim() || s.default || "";
    if (v) out[s.name] = v;
  }
  return out;
}
