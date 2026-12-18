import assert from "node:assert/strict";
import { test } from "node:test";
import {
  addVariable,
  canResume,
  checkValues,
  defaultsOf,
  inputsOf,
  isValidName,
  mainVariable,
  parseBatchCsv,
  parseCsvRows,
  specsOf,
  templateCsv,
  unfinishedRows,
  variablesOf,
} from "./textGenForm.ts";

type Spec = { name: string; label?: string; type?: "text" | "paragraph" | "select" | "number"; required?: boolean; default?: string; options?: string[] };
const specs: Spec[] = [
  { name: "product", required: true },
  { name: "tone", type: "select", options: ["fun", "serious"], default: "fun" },
  { name: "count", type: "number" },
];

test("variables are the distinct {{names}} of the prompt, in order", () => {
  assert.deepEqual(variablesOf("Slogan for {{ product }} in {{tone}}, again {{product}}"), ["product", "tone"]);
  assert.deepEqual(variablesOf("{{ товар }} и {{_x1}}"), ["товар", "_x1"]);
  assert.deepEqual(variablesOf("{{1bad}} {{two words}} {single} {{}}"), []);
  assert.equal(variablesOf(Array.from({ length: 30 }, (_, i) => `{{v${i}}}`).join(" ")).length, 20);
});

test("a spec exists for every placeholder, declared or plain", () => {
  const got = specsOf("{{product}} {{tone}} {{other}}", specs.slice(0, 2));
  assert.equal(got.length, 3);
  assert.equal(got[1].default, "fun");
  assert.deepEqual(got[2], { name: "other" });
  // a declaration of something not in the prompt is dropped
  assert.deepEqual(specsOf("{{product}}", specs).map((s) => s.name), ["product"]);
});

test("adding a field appends it to the prompt once", () => {
  assert.deepEqual(addVariable("Write about", "topic"), { prompt: "Write about\n{{topic}}" });
  assert.deepEqual(addVariable("Write about\n", " topic "), { prompt: "Write about\n{{topic}}" });
  assert.deepEqual(addVariable("", "a"), { prompt: "{{a}}" });
  assert.equal(addVariable("{{topic}}", "topic").problem, "exists");
  assert.equal(addVariable("x", "two words").problem, "invalid");
  assert.equal(addVariable("x", "").problem, "invalid");
  assert.equal(addVariable(Array.from({ length: 20 }, (_, i) => `{{v${i}}}`).join(" "), "more").problem, "full");
  assert.ok(isValidName("название") && !isValidName("9a") && !isValidName("a-b"));
});

test("the main field is the chosen one, else the first text field", () => {
  assert.equal(mainVariable(specs, "tone"), "tone");
  assert.equal(mainVariable(specs, "gone"), "product");
  assert.equal(mainVariable([{ name: "n", type: "number" }, { name: "body", type: "paragraph" }]), "body");
  assert.equal(mainVariable([{ name: "n", type: "number" }]), "n");
  assert.equal(mainVariable([]), "");
});

test("a form is checked like the server checks it", () => {
  assert.deepEqual(defaultsOf(specs), { product: "", tone: "fun", count: "" });
  assert.deepEqual(checkValues(specs, {}), { product: "required" });
  assert.deepEqual(checkValues(specs, { product: "tea", tone: "sad", count: "x" }), { tone: "option", count: "number" });
  assert.deepEqual(checkValues(specs, { product: "tea", count: "2.5" }), {});
  assert.deepEqual(checkValues(specs, { product: "x".repeat(2001) }), { product: "too_long" });
  assert.deepEqual(inputsOf(specs, { product: " tea ", tone: "", count: "  " }), { product: "tea" });
});

test("the CSV template has the fields as its header and one example line", () => {
  assert.equal(templateCsv(specs), "﻿product,tone,count\r\n,fun,1\r\n");
  const back = parseBatchCsv(specs, templateCsv(specs));
  assert.equal(back.ok, true);
});

test("CSV rows: quotes, line breaks inside quotes, separators, BOM", () => {
  assert.deepEqual(parseCsvRows('a,b\r\n"x, y","say ""hi"""\r\n"two\nlines",z\n\n').rows, [["a", "b"], ["x, y", 'say "hi"'], ["two\nlines", "z"]]);
  assert.deepEqual(parseCsvRows("a;b\n1;2").rows, [["a", "b"], ["1", "2"]]);
  assert.deepEqual(parseCsvRows("a\tb\n1\t2").rows, [["a", "b"], ["1", "2"]]);
  assert.deepEqual(parseCsvRows("﻿a,b\n1,2").rows[0], ["a", "b"]);
  assert.equal(parseCsvRows('a\n"open').badQuote, true);
  assert.equal(parseCsvRows('a\nx"y').badQuote, true);
});

test("a batch CSV keeps the form's columns and drops the rest", () => {
  const r = parseBatchCsv(specs, "Notes, TONE ,Product\nn1,serious,tea\n,,\nn2,,\"cof,fee\"\n");
  assert.ok(r.ok);
  if (r.ok) {
    assert.deepEqual(r.columns, ["product", "tone"]);
    assert.deepEqual(r.rows, [{ tone: "serious", product: "tea" }, { tone: "", product: "cof,fee" }]);
  }
});

test("a batch CSV is refused for the same reasons as on the server", () => {
  const reason = (text: string) => {
    const r = parseBatchCsv(specs, text);
    return r.ok ? "ok" : r.reason;
  };
  assert.equal(reason(""), "empty");
  assert.equal(reason("  \n "), "empty");
  assert.equal(reason("foo,bar\n1,2"), "no_columns");
  assert.equal(reason("tone\nfun"), "missing_column");
  assert.equal(reason("product,PRODUCT\na,b"), "duplicate_column");
  assert.equal(reason("product\n"), "no_rows");
  assert.equal(reason('product\n"open'), "bad_csv");
  assert.equal(reason('product\n"example"x'), "bad_csv");
  assert.equal(reason("product\nvalue\0"), "bad_csv");
  assert.equal(reason("product\n" + ("я".repeat(1400) + "\n").repeat(200)), "too_large");
  const rows200 = "product\n" + "x\n".repeat(200);
  assert.equal(reason(rows200), "ok");
  assert.equal(reason(rows200 + "x\n"), "too_many_rows");
  assert.equal(reason("product\n" + "a".repeat(600 * 1024)), "too_large");
  const m = parseBatchCsv(specs, "tone\nfun");
  assert.deepEqual(m, { ok: false, reason: "missing_column", column: "product" });
  // a field with a default does not need its column
  assert.equal(parseBatchCsv([{ name: "a", required: true, default: "z" }, { name: "b" }], "b\n1").ok, true);
});

test("run the rest is offered for a stopped or cut-off batch with rows left", () => {
  const rows = (...status: string[]) => ({ rows: status.map((s) => ({ status: s })) });
  assert.equal(unfinishedRows(rows("done", "failed", "pending", "running", "stopped")), 3);
  assert.equal(unfinishedRows(rows("done", "failed")), 0);
  assert.equal(canResume({ status: "interrupted", ...rows("done", "stopped") }), true);
  assert.equal(canResume({ status: "stopped", ...rows("done", "pending") }), true);
  // nothing left, still running, or finished: no action
  assert.equal(canResume({ status: "interrupted", ...rows("done", "failed") }), false);
  assert.equal(canResume({ status: "running", ...rows("pending") }), false);
  assert.equal(canResume({ status: "done", ...rows("done") }), false);
});

test("a generated CSV matches fields that differ only by case", () => {
  const names = [{ name: "topic", default: "lower" }, { name: "Topic", default: "upper" }];
  assert.deepEqual(parseBatchCsv(names, templateCsv(names)), {
    ok: true,
    columns: ["topic", "Topic"],
    rows: [{ topic: "lower", Topic: "upper" }],
  });
  assert.deepEqual(parseBatchCsv(names, "TOPIC\nexample"), { ok: false, reason: "ambiguous_column", column: "TOPIC" });
  assert.deepEqual(parseBatchCsv(names, " \ntopic,Topic\na,b"), { ok: false, reason: "no_columns" });
});
