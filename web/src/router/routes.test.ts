import assert from "node:assert/strict";
import { test } from "node:test";
import { appPath, integrationsPath, knowledgePath, legacyRedirect, orbitPath, parseRoute, safeNext, settingsPath, toPath } from "./routes.ts";

test("parses every console path and serializes it back", () => {
  const paths = [
    "/",
    "/account",
    "/operator",
    "/o/x",
    "/o/x/home",
    "/o/x/studio",
    "/o/x/agents",
    "/o/x/knowledge",
    "/o/x/knowledge/l-1",
    "/o/x/knowledge/l-1/search",
    "/o/x/knowledge/l-1/settings",
    "/o/x/integrations",
    "/o/x/integrations/providers",
    "/o/x/integrations/tools",
    "/o/x/integrations/triggers",
    "/o/x/marketplace",
    "/o/x/snippets",
    "/o/x/agents/ag1",
    "/o/x/text-generators/tg1",
    "/o/x/text-generators/tg1/logs",
    "/o/x/agents/ag1/access",
    "/o/x/agents/ag1/logs",
    "/o/x/agents/ag1/monitoring",
    "/o/x/integrations/skills",
    "/o/x/integrations/strategies",
    "/o/x/integrations/filescan",
    "/o/x/integrations/sources",
    "/o/x/integrations/plugin-permissions",
    "/o/x/integrations/plugin-debug",
    "/o/x/integrations/plugin-endpoints",
    "/o/x/apps/a1",
    "/o/x/apps/a1/access",
    "/o/x/apps/a1/logs",
    "/o/x/apps/a1/annotations",
    "/o/x/apps/a1/monitoring",
  ];
  for (const p of paths) {
    const r = parseRoute(p);
    assert.notEqual(r.kind, "missing", p);
    assert.equal(toPath(r), p);
  }
});

test("reads the fields", () => {
  assert.deepEqual(parseRoute("/o/x/apps/a1/logs"), { kind: "orbit", orbit: "x", tab: "apps", item: "a1", view: "logs" });
  assert.deepEqual(parseRoute("/o/x"), { kind: "orbit", orbit: "x" });
  assert.deepEqual(parseRoute("/o/x/studio/"), { kind: "orbit", orbit: "x", tab: "studio" });
  assert.deepEqual(parseRoute("/o/x/integrations/triggers"), { kind: "orbit", orbit: "x", tab: "integrations", item: "triggers" });
  assert.deepEqual(parseRoute("/o/x/knowledge/l1/search"), { kind: "orbit", orbit: "x", tab: "knowledge", item: "l1", view: "search" });
});

test("rejects what is not a console page", () => {
  for (const p of [
    "/o",
    "/o/",
    "/o/x/nope",
    "/o/x/apps",
    "/o/x/apps/a1/runs",
    "/o/x/apps/a1/site",
    "/o/x/apps/a1/logs/r1",
    "/o/x/studio/s1",
    "/o/x/home/h1",
    "/o/x/marketplace/m1",
    "/o/x/knowledge/l1/access",
    "/o/x/knowledge/l1/search/extra",
    "/o/x/integrations/models",
    "/o/x/integrations/tools/t1",
    "/o/x/apps//logs",
    "/o/x y",
    "/o/x/apps/a 1",
    "/account/x",
    "/c/abc",
    "/foo",
    "/o/%E0%A4%A",
    // the earlier scheme is not a page any more, it is redirected
    "/o/x/assistants",
    "/o/x/flows/f1",
    "/o/x/libraries",
    "/o/x/templates",
    "/o/x/members",
  ]) {
    assert.equal(parseRoute(p).kind, "missing", p);
  }
});

test("builds paths and encodes ids", () => {
  assert.equal(appPath("a b", "f/1"), "/o/a%20b/apps/f%2F1");
  assert.equal(appPath("x", "a1", "access"), "/o/x/apps/a1/access");
  assert.equal(knowledgePath("x", "l1", "settings"), "/o/x/knowledge/l1/settings");
  assert.equal(knowledgePath("x"), "/o/x/knowledge");
  assert.equal(integrationsPath("x", "tools"), "/o/x/integrations/tools");
  assert.equal(integrationsPath("x"), "/o/x/integrations");
  assert.equal(orbitPath("x"), "/o/x");
  assert.equal(orbitPath("x", "studio"), "/o/x/studio");
  assert.equal(settingsPath("x", "members"), "/o/x/home?settings=members");
});

test("every address of the earlier console redirects to its new place", () => {
  const moved: Record<string, string> = {
    "/o/x/templates": "/o/x/home",
    "/o/x/assistants": "/o/x/studio",
    "/o/x/flows": "/o/x/studio",
    "/o/x/libraries": "/o/x/knowledge",
    "/o/x/tools": "/o/x/integrations/tools",
    "/o/x/providers": "/o/x/integrations/providers",
    "/o/x/notify": "/o/x/home?settings=notify",
    "/o/x/spend": "/o/x/home?settings=spend",
    "/o/x/insights": "/o/x/home?settings=analytics",
    "/o/x/members": "/o/x/home?settings=members",
    "/o/x/plan": "/o/x/home?settings=plan",
    "/o/x/audit": "/o/x/home?settings=audit",
    "/o/x/settings": "/o/x/home?settings=general",
    "/o/x/assistants/a1": "/o/x/apps/a1",
    "/o/x/assistants/a1/access": "/o/x/apps/a1/access",
    "/o/x/assistants/a1/site": "/o/x/apps/a1/access",
    "/o/x/assistants/a1/logs": "/o/x/apps/a1/logs",
    "/o/x/assistants/a1/monitoring": "/o/x/apps/a1/monitoring",
    "/o/x/flows/f1": "/o/x/apps/f1",
    "/o/x/flows/f1/runs": "/o/x/apps/f1?panel=history",
    "/o/x/flows/f1/runs/r_1": "/o/x/apps/f1?panel=history&run=r_1",
    "/o/x/flows/f1/triggers": "/o/x/apps/f1/access",
    "/o/x/flows/f1/api": "/o/x/apps/f1/access",
    "/o/x/flows/f1/share": "/o/x/apps/f1/access",
    "/o/x/flows/f1/versions": "/o/x/apps/f1?panel=versions",
    "/o/x/flows/f1/logs": "/o/x/apps/f1/logs",
    "/o/x/flows/f1/monitoring": "/o/x/apps/f1/monitoring",
    "/o/x/libraries/l-1": "/o/x/knowledge/l-1",
    "/o/x/libraries/l-1/search": "/o/x/knowledge/l-1/search",
    "/o/x/libraries/l-1/settings": "/o/x/knowledge/l-1/settings",
    "/o/x/assistants/": "/o/x/studio",
  };
  for (const [old, now] of Object.entries(moved)) {
    assert.equal(legacyRedirect(old), now, old);
    // what it redirects to is a real page
    const r = parseRoute(now.split("?")[0]);
    assert.notEqual(r.kind, "missing", now);
  }
});

test("current and nonsense addresses are not redirected", () => {
  for (const p of [
    "/",
    "/account",
    "/o/x",
    "/o/x/home",
    "/o/x/studio",
    "/o/x/apps/a1/access",
    "/o/x/knowledge/l1",
    "/o/x/nope",
    "/o/x/assistants/a1/runs",
    "/o/x/assistants/a1/triggers",
    "/o/x/assistants/a1/api",
    "/o/x/assistants/a1/share",
    "/o/x/flows/f1/access",
    "/o/x/flows/f1/site",
    "/o/x/flows/f1/triggers/t1",
    "/o/x/flows/f1/runs/r1/extra",
    "/o/x/flows/f1/versions/v1",
    "/o/x/flows//runs",
    "/o/x/assistants/a1/logs/r1",
    "/o/x/libraries/l1/access",
    "/o/x/libraries/l1/search/extra",
    "/o/x/templates/t1",
    "/o/x/tools/t1",
    "/o/x/members/m1",
    "/o/x/toString",
    "/o/x/constructor",
    "/o/x/flows/f1/constructor",
    "/o/x y/assistants",
    "/o/%E0%A4%A/assistants",
    "/foo/x/assistants",
  ]) {
    assert.equal(legacyRedirect(p), null, p);
  }
});

test("safeNext accepts only same-origin console pages", () => {
  assert.equal(safeNext("/o/x/apps/f1"), "/o/x/apps/f1");
  assert.equal(safeNext("/o/x/apps/f1?a=1#b"), "/o/x/apps/f1");
  assert.equal(safeNext("/account"), "/account");
  // an old link followed after sign-in lands on the new page
  assert.equal(safeNext("/o/x/flows/f1"), "/o/x/apps/f1");
  assert.equal(safeNext("/o/x/members?a=1"), "/o/x/home?settings=members");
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
