import assert from "node:assert/strict";
import { test } from "node:test";
import {
  canMove,
  forServer,
  moveStep,
  sameSteps,
  setStep,
  tidy,
  validate,
  type PipelineStep,
} from "./knowledgePipelineModel.ts";

function steps(): PipelineStep[] {
  return [
    { type: "extract", enabled: true },
    { type: "clean", enabled: true, clean: { strip_whitespace: true, strip_urls: false, strip_emails: false, rules: [] } },
    {
      type: "split",
      enabled: true,
      split: { mode: "general", max_tokens: 400, overlap: 50, separator: "", parent: { by: "paragraph", max_tokens: 1500, separator: "" } },
    },
    { type: "llm", enabled: false, llm: { task: "summary", credential_id: "", model: "", language: "auto", per_chunk: 5 } },
    { type: "metadata", enabled: false, metadata: [] },
    { type: "embed", enabled: true, info: { model: "emb" } },
  ];
}

test("only the model and metadata steps move, and only past each other", () => {
  const s = steps();
  assert.equal(canMove(s, 3, 1), true);
  assert.equal(canMove(s, 4, -1), true);
  for (const [i, dir] of [[0, 1], [1, -1], [1, 1], [2, 1], [2, -1], [3, -1], [4, 1], [5, -1]] as const) {
    assert.equal(canMove(s, i, dir), false, `step ${i} by ${dir}`);
  }
  const moved = moveStep(s, 3, 1);
  assert.deepEqual(moved.map((x) => x.type), ["extract", "clean", "split", "metadata", "llm", "embed"]);
  assert.equal(moveStep(s, 0, 1), s, "a refused move returns the same list");
  assert.equal(s[3].type, "llm", "moving does not change the original");
});

test("embed info is not part of what is saved or compared", () => {
  const a = steps();
  const b = steps();
  b[5] = { type: "embed", enabled: true };
  assert.equal(sameSteps(a, b), true);
  assert.equal("info" in forServer(a)[5], false);
  assert.equal(sameSteps(a, setStep(b, 1, { enabled: false })), false);
});

test("a model step that is on needs a model; one that is off does not", () => {
  let s = steps();
  assert.deepEqual(validate(s), []);
  s = setStep(s, 3, { enabled: true });
  assert.deepEqual(validate(s), [{ step: "llm", code: "model" }]);
  s = setStep(s, 3, { llm: { task: "summary", credential_id: "c1", model: "chat", language: "auto", per_chunk: 5 } });
  assert.deepEqual(validate(s), []);
});

test("questions need the general split", () => {
  let s = steps();
  s = setStep(s, 3, { enabled: true, llm: { task: "qa", credential_id: "c1", model: "chat", language: "ru", per_chunk: 3 } });
  assert.deepEqual(validate(s), []);
  s = setStep(s, 2, { split: { ...s[2].split!, mode: "parent_child" } });
  assert.deepEqual(validate(s), [{ step: "llm", code: "qa_split" }]);
});

test("replace rules are checked as regular expressions", () => {
  let s = steps();
  s = setStep(s, 1, { clean: { ...s[1].clean!, rules: [{ pattern: "(", replace: "" }, { pattern: "\\d+", replace: "#" }] } });
  assert.deepEqual(validate(s), [{ step: "clean", code: "regex" }]);
  s = setStep(s, 1, { enabled: false });
  assert.deepEqual(validate(s), [], "a step that is off is not checked");
});

test("metadata keys follow the document rules and may not repeat", () => {
  let s = steps();
  s = setStep(s, 4, {
    enabled: true,
    metadata: [{ key: "team", value: "a" }, { key: "Bad Key", value: "b" }, { key: "team", value: "c" }, { key: "document_id", value: "x" }, { key: "", value: "" }],
  });
  assert.deepEqual(validate(s).map((p) => p.code), ["meta_key", "meta_dup", "meta_key"]);
  const t = tidy(s);
  assert.equal(t[4].metadata!.length, 4, "blank pairs are dropped");
});
