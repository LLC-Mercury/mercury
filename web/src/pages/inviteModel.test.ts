import assert from "node:assert/strict";
import { test } from "node:test";
import { canResend, inviteOutcome, mailFailure } from "./inviteModel.ts";

test("an emailed invite is just sent", () => {
  assert.deepEqual(inviteOutcome({ emailed: true }), { kind: "sent" });
});

test("without email on the server the old copy-the-link flow stays, with no error", () => {
  assert.deepEqual(inviteOutcome({ emailed: false }), { kind: "link", why: "no_mail" });
});

test("a failed or limited send falls back to the link and says why", () => {
  assert.deepEqual(inviteOutcome({ emailed: false, email_error: "rate_limited" }), { kind: "link", why: "limited", code: "rate_limited" });
  assert.deepEqual(inviteOutcome({ emailed: false, email_error: "email_unreachable" }), { kind: "link", why: "failed", code: "email_unreachable" });
});

test("mailFailure groups the codes", () => {
  assert.equal(mailFailure("email_rejected"), "refused");
  assert.equal(mailFailure("email_unreachable"), "unreachable");
  assert.equal(mailFailure("email_auth"), "login");
  assert.equal(mailFailure("email_failed"), "other");
  assert.equal(mailFailure(undefined), "other");
});

test("Resend is offered only with email on the server", () => {
  assert.equal(canResend(true, true), true);
  assert.equal(canResend(false, true), false);
  assert.equal(canResend(undefined, true), false);
  assert.equal(canResend(true, false), false);
});
