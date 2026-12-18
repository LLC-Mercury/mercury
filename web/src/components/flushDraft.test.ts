import assert from "node:assert/strict";
import { test } from "node:test";
import { flushDraft } from "./flushDraft.ts";

test("a failed save blocks the next action and the draft can be retried", async () => {
  const draft = { current: "new draft" };
  const dirty = { current: true };
  const inflight = { current: null };
  let published = false;
  await assert.rejects(async () => {
    await flushDraft(draft, dirty, inflight, async () => { throw new Error("save failed"); });
    published = true;
  }, /save failed/);
  assert.equal(published, false);
  assert.equal(dirty.current, true);
  await flushDraft(draft, dirty, inflight, async (value) => { assert.equal(value, "new draft"); });
  assert.equal(dirty.current, false);
});

test("concurrent callers wait for edits made during the first save", async () => {
  let release!: () => void;
  const first = new Promise<void>((resolve) => { release = resolve; });
  const draft = { current: "first" };
  const dirty = { current: true };
  const inflight = { current: null };
  const saved: string[] = [];
  const save = async (value: string) => {
    saved.push(value);
    if (value === "first") await first;
  };
  const pending = flushDraft(draft, dirty, inflight, save);
  draft.current = "second";
  dirty.current = true;
  const next = flushDraft(draft, dirty, inflight, save);
  release();
  await Promise.all([pending, next]);
  assert.deepEqual(saved, ["first", "second"]);
});
