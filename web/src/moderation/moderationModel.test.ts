import { test } from "node:test";
import assert from "node:assert/strict";
import { apiUrlProblem, keywordProblem, MAX_KEYWORDS, parseKeywords } from "./moderationModel.ts";

test("parseKeywords trims, collapses spaces and drops empty lines and duplicates", () => {
  assert.deepEqual(parseKeywords("  Bomb \n\nbad   phrase\nBOMB, extra;x"), ["Bomb", "bad phrase", "extra", "x"]);
  assert.deepEqual(parseKeywords("   \n "), []);
  assert.deepEqual(parseKeywords("Запрещено\nзапрещено"), ["Запрещено"]);
});

test("keywordProblem enforces the limits", () => {
  const ok = Array.from({ length: MAX_KEYWORDS }, (_, i) => `w${i}`);
  assert.equal(keywordProblem(ok), "");
  assert.equal(keywordProblem([...ok, "one more"]), "many");
  assert.equal(keywordProblem(["x".repeat(101)]), "long");
  assert.equal(keywordProblem(["я".repeat(100)]), "");
});

test("apiUrlProblem accepts plain http(s) addresses only", () => {
  assert.equal(apiUrlProblem("https://moderation.example.com/check"), false);
  assert.equal(apiUrlProblem(" http://10.0.0.5:8080/x "), false);
  assert.equal(apiUrlProblem("ftp://x.test"), true);
  assert.equal(apiUrlProblem("https://user:pw@x.test/"), true);
  assert.equal(apiUrlProblem("not a url"), true);
});
