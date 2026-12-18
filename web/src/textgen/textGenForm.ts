// The form of a text generator: the {{variables}} of its prompt, the checks of
// what a person types, and the CSV of a batch. Pure functions, no imports of
// other modules at run time, so they can be tested on their own.
import type { VarSpec } from "../components/VarForm";

export const MAX_BATCH_ROWS = 200;
export const MAX_BATCH_BYTES = 512 * 1024;
export const MAX_VALUE = 2000;
export const MAX_FIELDS = 20;

const variableRe = /\{\{\s*([\p{L}_][\p{L}\p{N}_]{0,39})\s*\}\}/gu;
const nameRe = /^[\p{L}_][\p{L}\p{N}_]{0,39}$/u;

/** The distinct {{names}} in a prompt, in order (at most 20, as the server reads). */
export function variablesOf(prompt: string): string[] {
  return [...new Set([...prompt.matchAll(variableRe)].map((m) => m[1]))].slice(0, MAX_FIELDS);
}

/** One spec per placeholder: its declaration, or plain optional text. */
export function specsOf(prompt: string, declared: VarSpec[] | undefined): VarSpec[] {
  const by = new Map((declared ?? []).map((d) => [d.name, d]));
  return variablesOf(prompt).map((name) => by.get(name) ?? { name });
}

export function isValidName(name: string): boolean {
  return nameRe.test(name);
}

/**
 * addVariable puts {{name}} at the end of the prompt on a line of its own. A
 * name that is not valid, or already there, changes nothing and says why.
 */
export function addVariable(prompt: string, name: string): { prompt: string; problem?: "invalid" | "exists" | "full" } {
  name = name.trim();
  if (!isValidName(name)) return { prompt, problem: "invalid" };
  const have = variablesOf(prompt);
  if (have.includes(name)) return { prompt, problem: "exists" };
  if (have.length >= MAX_FIELDS) return { prompt, problem: "full" };
  const sep = prompt === "" || prompt.endsWith("\n") ? "" : "\n";
  return { prompt: `${prompt}${sep}{{${name}}}` };
}

/** The field that knowledge is searched with: the chosen one, else the first text or paragraph field, else the first. */
export function mainVariable(specs: VarSpec[], chosen?: string): string {
  if (chosen && specs.some((s) => s.name === chosen)) return chosen;
  const text = specs.find((s) => !s.type || s.type === "text" || s.type === "paragraph");
  return (text ?? specs[0])?.name ?? "";
}

/** The values a fresh form starts with: each field's default. */
export function defaultsOf(specs: VarSpec[]): Record<string, string> {
  return Object.fromEntries(specs.map((s) => [s.name, s.default ?? ""]));
}

export type FieldProblem = "required" | "number" | "option" | "too_long";

/** checkValues says what is wrong with each field; an empty object means the form can be sent. */
export function checkValues(specs: VarSpec[], values: Record<string, string>): Record<string, FieldProblem> {
  const out: Record<string, FieldProblem> = {};
  for (const s of specs) {
    const v = (values[s.name] ?? "").trim() || s.default || "";
    if (!v) {
      if (s.required) out[s.name] = "required";
    } else if ([...v].length > MAX_VALUE) out[s.name] = "too_long";
    else if (s.type === "select" && !(s.options ?? []).includes(v)) out[s.name] = "option";
    else if (s.type === "number" && !Number.isFinite(Number(v))) out[s.name] = "number";
  }
  return out;
}

/** What goes to the server: the fields that have a value, trimmed. */
export function inputsOf(specs: VarSpec[], values: Record<string, string>): Record<string, string> {
  const out: Record<string, string> = {};
  for (const s of specs) {
    const v = (values[s.name] ?? "").trim();
    if (v) out[s.name] = v;
  }
  return out;
}

/** A line of a CSV cell that a spreadsheet would run as a formula gets an apostrophe. */
function csvCell(raw: string): string {
  const v = /^[=+\-@\t\r]/.test(raw) ? `'${raw}` : raw;
  return /[",;\r\n]/.test(v) ? `"${v.replace(/"/g, '""')}"` : v;
}

/** The CSV to fill in: a header of the fields and one example line (a default, or the first option). */
export function templateCsv(specs: VarSpec[]): string {
  const example = specs.map((s) => s.default || (s.type === "select" ? (s.options?.[0] ?? "") : s.type === "number" ? "1" : ""));
  return "﻿" + [specs.map((s) => s.name), example].map((r) => r.map(csvCell).join(",")).join("\r\n") + "\r\n";
}

/** Splits CSV text into rows: quotes, doubled quotes, line breaks inside quotes; the separator is the commonest of , ; tab in the first line. */
export function parseCsvRows(text: string): { rows: string[][]; badQuote: boolean } {
  text = text.replace(/^﻿/, "");
  const first = text.slice(0, text.search(/[\r\n]|$/));
  const count = (c: string) => first.split(c).length - 1;
  let sep = ",";
  for (const c of [";", "\t"]) if (count(c) > count(sep)) sep = c;
  const rows: string[][] = [];
  let row: string[] = [];
  let cell = "";
  let quoted = false;
  let wasQuoted = false;
  let badQuote = false;
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    if (quoted) {
      if (c === '"' && text[i + 1] === '"') {
        cell += '"';
        i++;
      } else if (c === '"') {
        quoted = false;
      } else cell += c;
    } else if (c === '"' && cell === "" && !wasQuoted) {
      quoted = wasQuoted = true;
    } else if (c === '"') {
      badQuote = true;
      cell += c;
    } else if (c === sep) {
      row.push(cell);
      cell = "";
      wasQuoted = false;
    } else if (c === "\n" || c === "\r") {
      if (c === "\r" && text[i + 1] === "\n") i++;
      if (row.length > 0 || cell !== "" || wasQuoted) {
        row.push(cell);
        rows.push(row);
      }
      row = [];
      cell = "";
      wasQuoted = false;
    } else {
      if (wasQuoted) badQuote = true;
      cell += c;
    }
  }
  if (quoted) badQuote = true;
  if (cell !== "" || row.length > 0 || wasQuoted) {
    row.push(cell);
    rows.push(row);
  }
  return { rows, badQuote };
}

export type CsvProblem = "empty" | "bad_csv" | "no_columns" | "missing_column" | "duplicate_column" | "ambiguous_column" | "no_rows" | "too_many_rows" | "too_large";
export type CsvResult =
  | { ok: true; columns: string[]; rows: Record<string, string>[] }
  | { ok: false; reason: CsvProblem; column?: string };

/**
 * parseBatchCsv reads a batch the way the server will: the first line names
 * the columns (the form's fields, case-blind; others are ignored), every
 * required field without a default must have a column, 1 to 200 rows.
 */
export function parseBatchCsv(specs: VarSpec[], text: string): CsvResult {
  if (new TextEncoder().encode(text).length > MAX_BATCH_BYTES) return { ok: false, reason: "too_large" };
  if (text.trim() === "") return { ok: false, reason: "empty" };
  if (text.includes("\0")) return { ok: false, reason: "bad_csv" };
  const { rows: table, badQuote } = parseCsvRows(text);
  if (badQuote || table.length === 0) return { ok: false, reason: "bad_csv" };
  const exact = new Set(specs.map((s) => s.name));
  const folded = new Map<string, string[]>();
  for (const { name } of specs) {
    const key = name.toLowerCase();
    const matches = folded.get(key) ?? [];
    matches.push(name);
    folded.set(key, matches);
  }
  const col = new Map<number, string>();
  const have = new Set<string>();
  for (const [i, h] of table[0].entries()) {
    let name = h.trim();
    if (!exact.has(name)) {
      const matches = folded.get(name.toLowerCase());
      if (!matches) continue;
      if (matches.length > 1) return { ok: false, reason: "ambiguous_column", column: name };
      [name] = matches;
    }
    if (have.has(name)) return { ok: false, reason: "duplicate_column", column: name };
    col.set(i, name);
    have.add(name);
  }
  if (have.size === 0) return { ok: false, reason: "no_columns" };
  for (const s of specs) {
    if (s.required && !s.default && !have.has(s.name)) return { ok: false, reason: "missing_column", column: s.name };
  }
  const columns = specs.map((s) => s.name).filter((n) => have.has(n));
  const rows: Record<string, string>[] = [];
  for (const r of table.slice(1)) {
    const row: Record<string, string> = {};
    let filled = false;
    for (const [i, name] of col) {
      row[name] = (r[i] ?? "").trim();
      filled = filled || row[name] !== "";
    }
    if (!filled) continue;
    if (rows.length >= MAX_BATCH_ROWS) return { ok: false, reason: "too_many_rows" };
    rows.push(row);
  }
  if (rows.length === 0) return { ok: false, reason: "no_rows" };
  return { ok: true, columns, rows };
}

/** The statuses of a batch's rows that "run the rest" would run again. */
const UNFINISHED = new Set(["pending", "running", "stopped"]);

/**
 * unfinishedRows counts the rows of a batch with no result yet (waiting, cut
 * off by a stop or a restart). Finished rows, and rows the form refused, are not
 * run again.
 */
export function unfinishedRows(b: { rows: { status: string }[] }): number {
  return b.rows.filter((r) => UNFINISHED.has(r.status)).length;
}

/** canResume tells whether a batch offers "run the rest": it stopped or was cut off, and rows are left. */
export function canResume(b: { status: string; rows: { status: string }[] }): boolean {
  return (b.status === "interrupted" || b.status === "stopped") && unfinishedRows(b) > 0;
}
