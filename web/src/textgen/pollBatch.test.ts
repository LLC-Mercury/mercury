import assert from "node:assert/strict";
import { test } from "node:test";
import { pollBatch } from "./pollBatch.ts";

type Snapshot = { status: string; done: number };

test("the next poll waits for the previous request and stops at a terminal state", async () => {
  const first = Promise.withResolvers<Snapshot>();
  const reading = Promise.withResolvers<void>();
  const ended = Promise.withResolvers<void>();
  const seen: Snapshot[] = [];
  let calls = 0;
  const stop = pollBatch(async () => {
    if (++calls === 1) {
      reading.resolve();
      return first.promise;
    }
    return { status: "done", done: 2 };
  }, (value) => {
    seen.push(value);
    if (value.status === "done") ended.resolve();
  }, 1);
  try {
    await reading.promise;
    await new Promise((resolve) => setTimeout(resolve, 15));
    assert.equal(calls, 1);
    first.resolve({ status: "running", done: 1 });
    await ended.promise;
    assert.deepEqual(seen, [{ status: "running", done: 1 }, { status: "done", done: 2 }]);
    await new Promise((resolve) => setTimeout(resolve, 15));
    assert.equal(calls, 2);
  } finally {
    stop();
  }
});

test("a poll response is discarded after switching to another batch", async () => {
  const answer = Promise.withResolvers<Snapshot>();
  const reading = Promise.withResolvers<void>();
  let called = false;
  const stop = pollBatch(async () => {
    reading.resolve();
    return answer.promise;
  }, () => { called = true; }, 1);
  await reading.promise;
  stop();
  answer.resolve({ status: "running", done: 1 });
  await new Promise<void>((resolve) => setImmediate(resolve));
  assert.equal(called, false);
});
