import assert from "node:assert/strict";
import { test } from "node:test";
import { applyProposal, proposalChanges, type Draft, type Names } from "./agentDraft.ts";

const names: Names = {
  skills: { s1: "pdf-report", s2: "refunds" },
  connectors: { c1: "CRM", c2: "Search" },
  libraries: { l1: "Price list" },
};

function draft(): Draft {
  return {
    name: "Scout",
    config: {
      prompt: "Old prompt",
      greeting: "",
      credential_id: "cred",
      model: "m",
      params: {},
      history_tokens: 4000,
      kind: "agent",
      profile: { role: "Researcher", icon: "🔎" },
      agent: { tools: [{ connector: "c1", tools: ["find"] }], skills: ["s1"] },
      knowledge: { libraries: [] },
    },
  };
}

test("a diff lists only what differs, in a fixed order", () => {
  const ch = proposalChanges(
    draft(),
    { prompt: "New prompt", name: "Scout", role: "Researcher", strategy: "react", max_steps: 6, skills: ["s1", "s2"], connectors: ["c1"] },
    names,
  );
  assert.deepEqual(ch.map((c) => c.key), ["prompt", "strategy", "skills"]);
  assert.equal(ch[0].before, "Old prompt");
  assert.equal(ch[0].after, "New prompt");
  assert.equal(ch[1].before, "function_calling");
  assert.equal(ch[1].after, "react");
  assert.deepEqual(ch[2].added, ["refunds"]);
  assert.deepEqual(ch[2].removed, []);
});

test("a diff shows names for removed items and ignores empty text", () => {
  const ch = proposalChanges(draft(), { description: "", connectors: [], libraries: ["l1"] }, names);
  assert.deepEqual(ch.map((c) => c.key), ["connectors", "libraries"]);
  assert.deepEqual(ch[0].removed, ["CRM"]);
  assert.deepEqual(ch[1].added, ["Price list"]);
});

test("an identical proposal has no changes", () => {
  assert.deepEqual(proposalChanges(draft(), { prompt: "Old prompt", skills: ["s1"], connectors: ["c1"] }, names), []);
});

test("applying takes only the chosen keys and leaves the original alone", () => {
  const d = draft();
  const out = applyProposal(d, { name: "Bot", prompt: "New", skills: [], icon: "🤖" }, new Set(["prompt", "skills", "icon"]));
  assert.equal(out.name, "Scout");
  assert.equal(out.config.prompt, "New");
  assert.deepEqual(out.config.agent?.skills, []);
  assert.deepEqual(out.config.profile, { role: "Researcher", icon: "🤖" });
  assert.equal(d.config.prompt, "Old prompt");
});

test("applying connectors keeps the tool choice of those that stay", () => {
  const out = applyProposal(draft(), { connectors: ["c2", "c1"] }, new Set(["connectors"]));
  assert.deepEqual(out.config.agent?.tools, [{ connector: "c2" }, { connector: "c1", tools: ["find"] }]);
});

test("applying sets strategy, steps and knowledge; function_calling is stored as the default", () => {
  let out = applyProposal(draft(), { strategy: "react", max_steps: 9, libraries: ["l1"] }, new Set(["strategy", "max_steps", "libraries"]));
  assert.equal(out.config.agent?.strategy, "react");
  assert.equal(out.config.agent?.max_steps, 9);
  assert.deepEqual(out.config.knowledge?.libraries, ["l1"]);
  out = applyProposal(out, { strategy: "function_calling" }, new Set(["strategy"]));
  assert.equal(out.config.agent?.strategy, undefined);
});
