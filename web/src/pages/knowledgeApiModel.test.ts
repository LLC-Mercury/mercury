import assert from "node:assert/strict";
import { test } from "node:test";
import {
  canCreate,
  emptyForm,
  endpointBase,
  exampleRequest,
  expiryISO,
  expiryState,
  formProblem,
  keyBody,
  scopeNames,
  MAX_KEYS,
} from "./knowledgeApiModel.ts";

const now = new Date(2030, 0, 10, 12, 0, 0);

test("the form needs a name, a scope and a future expiry", () => {
  const f = emptyForm();
  assert.equal(formProblem(f, now), "name");
  f.name = "  Support bot ";
  assert.equal(formProblem(f, now), null);
  f.allBases = false;
  assert.equal(formProblem(f, now), "bases");
  f.libraryIds = ["a"];
  assert.equal(formProblem(f, now), null);
  f.expires = "2030-01-09";
  assert.equal(formProblem(f, now), "expiry");
  f.expires = "2030-01-10"; // today still counts: the key lasts until the end of the day
  assert.equal(formProblem(f, now), null);
  f.expires = "not a date";
  assert.equal(formProblem(f, now), "expiry");
  assert.equal(formProblem({ ...f, expires: "", name: "x".repeat(61) }, now), "name");
  assert.equal(formProblem({ ...f, expires: "", name: "я".repeat(60) }, now), null);
});

test("the request body carries only what applies", () => {
  const f = { ...emptyForm(), name: " Bot ", access: "write" as const };
  assert.deepEqual(keyBody(f), { name: "Bot", access: "write", all_bases: true });
  const scoped = keyBody({ ...f, allBases: false, libraryIds: ["a", "b"], expires: "2031-06-01" });
  assert.equal(scoped.all_bases, false);
  assert.deepEqual(scoped.library_ids, ["a", "b"]);
  assert.ok(scoped.expires_at && new Date(scoped.expires_at).getFullYear() >= 2031);
  // a list left over from an earlier choice is not sent for all bases
  assert.equal("library_ids" in keyBody({ ...f, libraryIds: ["a"] }), false);
});

test("expiryISO is the end of the day", () => {
  const d = new Date(expiryISO("2031-06-01")!);
  assert.equal(d.getHours(), 23);
  assert.equal(d.getMinutes(), 59);
  assert.equal(expiryISO(""), undefined);
  assert.equal(expiryISO("2031-6-1"), undefined);
});

test("expiry states", () => {
  assert.equal(expiryState({ expired: false }, now), "none");
  assert.equal(expiryState({ expired: true, expires_at: "2020-01-01T00:00:00Z" }, now), "expired");
  assert.equal(expiryState({ expired: false, expires_at: new Date(now.getTime() + 3 * 864e5).toISOString() }, now), "soon");
  assert.equal(expiryState({ expired: false, expires_at: new Date(now.getTime() + 30 * 864e5).toISOString() }, now), "active");
  // the server's clock may differ from ours: a past time is expired either way
  assert.equal(expiryState({ expired: false, expires_at: new Date(now.getTime() - 1000).toISOString() }, now), "expired");
});

test("scope names skip deleted bases", () => {
  assert.deepEqual(scopeNames({ all_bases: true, library_ids: [] }, { a: "A" }), []);
  assert.deepEqual(scopeNames({ all_bases: false, library_ids: ["a", "gone", "b"] }, { a: "A", b: "B" }), ["A", "B"]);
});

test("the endpoint and the example", () => {
  assert.equal(endpointBase("https://m.example.com/"), "https://m.example.com/api/v1/service/knowledge");
  const ex = exampleRequest("https://m.example.com", "mkb-abc…", "base-1", "refund policy");
  assert.match(ex, /\/api\/v1\/service\/knowledge\/bases\/base-1\/search/);
  assert.match(ex, /Authorization: Bearer mkb-abc…/);
  assert.match(ex, /"query":"refund policy"/);
});

test("an orbit has at most twenty keys", () => {
  assert.equal(canCreate(new Array(MAX_KEYS - 1)), true);
  assert.equal(canCreate(new Array(MAX_KEYS)), false);
});
