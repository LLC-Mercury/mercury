import assert from "node:assert/strict";
import { test } from "node:test";
import { initial, problems, specsOf, toInputs } from "./vars.ts";

const w = { required: "req", number: "num", option: "opt" };

test("specs come from the declarations, else from plain names", () => {
  assert.deepEqual(specsOf({ variable_specs: [{ name: "a", required: true }], variables: ["a"] }), [{ name: "a", required: true }]);
  assert.deepEqual(specsOf({ variables: ["x", "y"] }), [{ name: "x" }, { name: "y" }]);
  assert.deepEqual(specsOf({}), []);
});

test("a required empty field blocks, a default saves it", () => {
  const specs = [{ name: "persona", required: true }, { name: "topic", required: true, default: "news" }];
  assert.deepEqual(problems(specs, initial(specs), w), { persona: "req" });
  assert.deepEqual(problems(specs, { persona: "  ", topic: "" }, w), { persona: "req" });
  assert.deepEqual(problems(specs, { persona: "pirate", topic: "" }, w), {});
});

test("number and select are checked", () => {
  const specs = [{ name: "n", type: "number" as const }, { name: "s", type: "select" as const, options: ["a", "b"] }];
  assert.deepEqual(problems(specs, { n: "x", s: "c" }, w), { n: "num", s: "opt" });
  assert.deepEqual(problems(specs, { n: "3", s: "a" }, w), {});
  assert.deepEqual(problems(specs, { n: "", s: "" }, w), {});
});

test("inputs are trimmed with defaults and no empties", () => {
  const specs = [{ name: "a" }, { name: "b", default: "d" }, { name: "c" }];
  assert.deepEqual(toInputs(specs, { a: " x ", b: "", c: "" }), { a: "x", b: "d" });
});
