import assert from "node:assert/strict";
import { test } from "node:test";
import { nextTask, percent, showCard, taskPath, type Checklist } from "./checklistModel.ts";

const list = (done: boolean[], over: Partial<Checklist> = {}): Checklist => {
  const ids = ["provider", "app", "knowledge", "publish"] as const;
  return { tasks: ids.map((id, i) => ({ id, done: done[i] })), done: done.filter(Boolean).length, total: 4, state: "", visible: true, ...over };
};

test("each task links to where it is done", () => {
  assert.equal(taskPath("o1", "provider"), "/o/o1/integrations/providers");
  assert.equal(taskPath("o1", "app"), "/o/o1/studio");
  assert.equal(taskPath("o1", "knowledge"), "/o/o1/knowledge");
  assert.equal(taskPath("o1", "publish"), "/o/o1/studio");
  assert.equal(taskPath("a b", "app"), "/o/a%20b/studio");
});

test("the next task is the first one left", () => {
  assert.equal(nextTask(list([false, false, false, false])), "provider");
  assert.equal(nextTask(list([true, false, true, false])), "app");
  assert.equal(nextTask(list([true, true, true, true])), null);
});

test("progress", () => {
  assert.equal(percent(list([true, false, false, false])), 25);
  assert.equal(percent(list([true, true, true, true])), 100);
  assert.equal(percent({ done: 0, total: 0 }), 0);
});

test("the card hides when dismissed, done or told to", () => {
  assert.equal(showCard(null), false);
  assert.equal(showCard(list([false, false, false, false])), true);
  assert.equal(showCard(list([true, false, false, false], { state: "collapsed" })), true);
  assert.equal(showCard(list([false, false, false, false], { state: "dismissed" })), false);
  assert.equal(showCard(list([false, false, false, false], { visible: false })), false);
  assert.equal(showCard(list([true, true, true, true])), false);
});
