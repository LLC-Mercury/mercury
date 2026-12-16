import assert from "node:assert/strict";
import { test } from "node:test";
import { orbitPath, parseRoute, safeNext, toPath } from "./routes.ts";

test("parses every console path and serializes it back", () => {
  const paths = [
    "/",
    "/account",
    "/operator",
    "/o/x",
    "/o/x/assistants",
    "/o/x/flows",
    "/o/x/settings",
    "/o/x/flows/f1",
    "/o/x/flows/f1/runs",
    "/o/x/flows/f1/runs/r_1",
    "/o/x/assistants/a1",
    "/o/x/assistants/a1/access",
    "/o/x/assistants/a1/site",
    "/o/x/assistants/a1/logs",
    "/o/x/assistants/a1/monitoring",
    "/o/x/flows/f1/triggers",
    "/o/x/flows/f1/api",
    "/o/x/flows/f1/share",
    "/o/x/flows/f1/versions",
    "/o/x/flows/f1/logs",
    "/o/x/flows/f1/monitoring",
    "/o/x/libraries/l-1",
    "/o/x/libraries/l-1/search",
    "/o/x/libraries/l-1/settings",
    "/o/x/templates",
  ];
  for (const p of paths) {
    const r = parseRoute(p);
    assert.notEqual(r.kind, "missing", p);
    assert.equal(toPath(r), p);
  }
});

test("reads the fields", () => {
  assert.deepEqual(parseRoute("/o/x/flows/f1/runs/r1"), { kind: "orbit", orbit: "x", tab: "flows", item: "f1", view: "runs", run: "r1" });
  assert.deepEqual(parseRoute("/o/x"), { kind: "orbit", orbit: "x" });
  assert.deepEqual(parseRoute("/o/x/flows/"), { kind: "orbit", orbit: "x", tab: "flows" });
});

test("rejects what is not a console page", () => {
  for (const p of [
    "/o",
    "/o/",
    "/o/x/nope",
    "/o/x/tools/t1",
    "/o/x/assistants/a1/runs",
    "/o/x/flows/f1/access",
    "/o/x/flows/f1/triggers/t1",
    "/o/x/assistants/a1/logs/r1",
    "/o/x/assistants/a1/runs",
    "/o/x/assistants/a1/triggers",
    "/o/x/libraries/l1/access",
    "/o/x/libraries/l1/search/extra",
    "/o/x/templates/t1",
    "/o/x/flows/f1/runs/r1/extra",
    "/o/x/flows//runs",
    "/o/x y",
    "/o/x/flows/f 1",
    "/account/x",
    "/c/abc",
    "/foo",
    "/o/%E0%A4%A",
  ]) {
    assert.equal(parseRoute(p).kind, "missing", p);
  }
});

test("reads the section of an item", () => {
  assert.deepEqual(parseRoute("/o/x/libraries/l1/search"), { kind: "orbit", orbit: "x", tab: "libraries", item: "l1", view: "search" });
  assert.deepEqual(parseRoute("/o/x/templates"), { kind: "orbit", orbit: "x", tab: "templates" });
});

test("encodes ids on the way out", () => {
  assert.equal(orbitPath("a b", "flows", "f/1"), "/o/a%20b/flows/f%2F1");
  assert.equal(orbitPath("x"), "/o/x");
});

test("safeNext accepts only same-origin console pages", () => {
  assert.equal(safeNext("/o/x/flows/f1"), "/o/x/flows/f1");
  assert.equal(safeNext("/o/x/flows/f1?a=1#b"), "/o/x/flows/f1");
  assert.equal(safeNext("/account"), "/account");
  for (const bad of [
    null,
    "",
    "/",
    "//evil.example/o/x",
    "/\\evil.example",
    "https://evil.example/o/x",
    "javascript:alert(1)",
    "o/x",
    "/foo",
    "/o/x\n/flows",
    "/o/x/nope",
  ]) {
    assert.equal(safeNext(bad), null, String(bad));
  }
});
