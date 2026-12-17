import assert from "node:assert/strict";
import { test } from "node:test";
import { MIN_PASSWORD, passwordProblem, resetFailure, resetPageOf, resetToken } from "./resetModel.ts";

test("passwordProblem follows the server rules", () => {
  assert.equal(passwordProblem("short", "short"), "too_short");
  assert.equal(passwordProblem("1234567", "1234567"), "too_short");
  assert.equal(passwordProblem("12345678", "12345678"), null);
  assert.equal(passwordProblem("12345678", "12345679"), "mismatch");
  assert.equal(passwordProblem("x".repeat(1025), "x".repeat(1025)), "too_long");
  assert.equal(MIN_PASSWORD, 8);
});

test("passwordProblem counts characters, not bytes", () => {
  // Eight Cyrillic letters are 16 bytes but 8 characters: enough.
  assert.equal(passwordProblem("парольоч", "парольоч"), null);
  // Seven are not, however many bytes they take.
  assert.equal(passwordProblem("парольо", "парольо"), "too_short");
  // A surrogate pair is one character.
  assert.equal(passwordProblem("😀😀😀😀😀😀😀", "😀😀😀😀😀😀😀"), "too_short");
  assert.equal(passwordProblem("😀😀😀😀😀😀😀😀", "😀😀😀😀😀😀😀😀"), null);
});

test("resetToken takes the address first, then the kept one, and only plausible tokens", () => {
  const tok = "aB3_-aB3_-aB3_-aB3_-aB3_-aB3_-aB3_-aB3_-xyz";
  assert.equal(resetToken(`?token=${tok}`, null), tok);
  assert.equal(resetToken("", tok), tok);
  assert.equal(resetToken("?token=" + tok, "zzzzzzzzzzzzzzzzzzzz"), tok);
  assert.equal(resetToken("", null), null);
  assert.equal(resetToken("?token=", null), null);
  assert.equal(resetToken("?token=short", null), null);
  assert.equal(resetToken("?token=<script>alert(1)</script>", null), null);
  assert.equal(resetToken("?other=1", "has spaces and symbols!!!!!!!"), null);
});

test("resetPageOf recognises the two pages only", () => {
  assert.equal(resetPageOf("/forgot"), "forgot");
  assert.equal(resetPageOf("/reset"), "reset");
  assert.equal(resetPageOf("/reset/"), "reset");
  assert.equal(resetPageOf("/"), null);
  assert.equal(resetPageOf("/reset/x"), null);
  assert.equal(resetPageOf("/o/abc"), null);
});

test("resetFailure sorts the error codes", () => {
  assert.equal(resetFailure("reset_invalid"), "dead");
  assert.equal(resetFailure("rate_limited"), "limited");
  assert.equal(resetFailure("validation"), "weak");
  assert.equal(resetFailure("account_disabled"), "disabled");
  assert.equal(resetFailure("internal"), "other");
  assert.equal(resetFailure(undefined), "other");
});
