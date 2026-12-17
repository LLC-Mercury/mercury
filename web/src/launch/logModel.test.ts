import assert from "node:assert/strict";
import { test } from "node:test";
import { isRunLog, statusLabel, statusTone } from "./logModel.ts";

test("status tones", () => {
  assert.equal(statusTone("succeeded"), "ok");
  assert.equal(statusTone("done"), "ok");
  assert.equal(statusTone("failed"), "bad");
  assert.equal(statusTone("stopped"), "bad");
  assert.equal(statusTone("waiting"), "wait");
  assert.equal(statusTone("running"), "wait");
});

test("only form flows get the run wording", () => {
  assert.equal(isRunLog("flow"), true);
  assert.equal(isRunLog("chat_flow"), false);
  assert.equal(isRunLog("assistant"), false);
  assert.equal(isRunLog(undefined), false);
});

test("status label falls back to the raw value", () => {
  const t = { succeeded: "done", failed: "error" };
  assert.equal(statusLabel(t, "failed"), "error");
  assert.equal(statusLabel(t, "done"), "done");
  assert.equal(statusLabel(t, "weird"), "weird");
});
