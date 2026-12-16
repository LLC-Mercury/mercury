import { test } from "node:test";
import assert from "node:assert/strict";
import { envIssues, envPayload, newEnvName, systemVarsFor, withType, MAX_ENV, type EnvVar } from "./envModel.ts";

const v = (name: string, type: EnvVar["type"] = "string", value = "x"): EnvVar => ({ name, type, value });

test("envIssues follows the server rules", () => {
  assert.deepEqual(envIssues([v("API_URL"), v("_x1"), v("a")]), []);
  assert.deepEqual(envIssues([v("9bad")]), [{ index: 0, code: "bad_name" }]);
  assert.deepEqual(envIssues([v("with space")]), [{ index: 0, code: "bad_name" }]);
  assert.deepEqual(envIssues([v("")]), [{ index: 0, code: "bad_name" }]);
  assert.deepEqual(envIssues([v("A".repeat(65))]), [{ index: 0, code: "bad_name" }]);
  assert.deepEqual(envIssues([v("A".repeat(64))]), []);
  assert.deepEqual(envIssues([v("A"), v("B"), v("A")]), [{ index: 2, code: "duplicate" }]);
  assert.deepEqual(envIssues([v("N", "number", "3.5")]), []);
  assert.deepEqual(envIssues([v("N", "number", "abc")]), [{ index: 0, code: "bad_number" }]);
  assert.deepEqual(envIssues([v("N", "number", "")]), [{ index: 0, code: "bad_number" }]);
  const many = Array.from({ length: MAX_ENV + 1 }, (_, i) => v(`V${i}`));
  assert.deepEqual(envIssues(many), [{ index: -1, code: "too_many" }]);
  assert.deepEqual(envIssues(many.slice(0, MAX_ENV)), []);
});

test("envPayload keeps the id and sends a kept secret without a value", () => {
  const out = envPayload([{ id: "e1", name: " TOKEN ", type: "secret", value: "", has_value: true }, { name: "URL", type: "string", value: "https://x" }]);
  assert.deepEqual(out, [
    { id: "e1", name: "TOKEN", type: "secret", value: "" },
    { name: "URL", type: "string", value: "https://x" },
  ]);
  assert.equal(envPayload([{ id: "e1", name: "T", type: "secret", value: "new", has_value: true }])[0].value, "new");
});

test("newEnvName picks a free name", () => {
  assert.equal(newEnvName([]), "VAR");
  assert.equal(newEnvName([v("VAR")]), "VAR_2");
  assert.equal(newEnvName([v("VAR"), v("VAR_2")]), "VAR_3");
});

test("changing a secret to another type drops its hidden value", () => {
  const s: EnvVar = { id: "e1", name: "T", type: "secret", value: "", has_value: true };
  const plain = withType(s, "string");
  assert.equal(plain.type, "string");
  assert.equal(plain.has_value, undefined);
  assert.equal(plain.value, "");
  assert.equal(withType(v("A", "string", "keep"), "number").value, "keep");
  assert.equal(withType(s, "secret"), s);
});

test("chat-only system variables appear only in chat flows", () => {
  const names = (k: string) => systemVarsFor(k).map((s) => s.name);
  assert.ok(names("chat").includes("query") && names("chat").includes("dialogue_count"));
  assert.ok(!names("flow").includes("query"));
  for (const n of ["run_id", "flow_id", "app_version", "user_id", "source", "timestamp"]) assert.ok(names("flow").includes(n), n);
});
