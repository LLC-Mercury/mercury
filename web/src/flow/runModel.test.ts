import assert from "node:assert/strict";
import { test } from "node:test";
import { withDefaults } from "./runModel.ts";

test("defaults fill empty fields by type", () => {
  const out = withDefaults(
    [
      { name: "count", type: "number", default: "3" },
      { name: "mode", type: "select", options: ["fast", "slow"], default: "slow" },
      { name: "note", type: "text", default: "hi" },
      { name: "flag", type: "checkbox", default: "true" },
      { name: "none", type: "text" },
    ],
    {},
  );
  assert.deepEqual(out, { count: 3, mode: "slow", note: "hi" });
});

test("typed values are kept and the same object comes back when nothing changes", () => {
  const cur = { count: 7 };
  assert.equal(withDefaults([{ name: "count", type: "number", default: "3" }], cur), cur);
  assert.deepEqual(withDefaults([{ name: "count", type: "number", default: "3" }, { name: "t", type: "text", default: "x" }], cur), { count: 7, t: "x" });
});

test("a bad number or an unknown select option is skipped", () => {
  const cur = {};
  assert.equal(withDefaults([{ name: "n", type: "number", default: "abc" }], cur), cur);
  assert.equal(withDefaults([{ name: "s", type: "select", options: ["a"], default: "b" }], cur), cur);
});

import { isPartialFailure, markNodes } from "./runModel.ts";

test("a loop body that failed once of four", () => {
  const steps = [
    { node_id: "a", status: "succeeded", ms: 5 },
    { node_id: "a", status: "failed", ms: 5 },
    { node_id: "a", status: "succeeded", ms: 5 },
    { node_id: "a", status: "succeeded", ms: 5 },
  ];
  const m = markNodes(steps).get("a")!;
  assert.deepEqual([m.status, m.count, m.failed, m.ms], ["failed", 4, 1, 20]);
  assert.equal(isPartialFailure(m), true);
});

test("all failed, none failed, running", () => {
  assert.equal(isPartialFailure(markNodes([{ node_id: "a", status: "failed" }, { node_id: "a", status: "failed" }]).get("a")!), false);
  assert.equal(isPartialFailure(markNodes([{ node_id: "a", status: "succeeded" }]).get("a")!), false);
  assert.equal(markNodes([{ node_id: "a", status: "succeeded" }, { node_id: "a", status: "running" }]).get("a")!.status, "running");
});
