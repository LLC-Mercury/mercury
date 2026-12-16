import { test } from "node:test";
import assert from "node:assert/strict";
import { endTokens } from "./chatEnd.ts";

test("a console turn reports its tokens", () => {
  assert.deepEqual(endTokens({ usage: { input_tokens: 30, output_tokens: 15 } }), { tokens_in: 30, tokens_out: 15 });
});

test("a public page's last event has no usage: counts are zero, nothing throws", () => {
  assert.deepEqual(endTokens({}), { tokens_in: 0, tokens_out: 0 });
  assert.deepEqual(endTokens({ usage: null }), { tokens_in: 0, tokens_out: 0 });
});
