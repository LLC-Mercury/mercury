import assert from "node:assert/strict";
import { test } from "node:test";
import { canInstall, debugCommands, hoursLeft, humanBytes, lifetimeChoices, sameSettings, shellQuote, statusClass } from "./pluginsModel.ts";

test("canInstall follows the policy", () => {
  assert.equal(canInstall("owner", "owners"), true);
  assert.equal(canInstall("admin", "owners"), false);
  assert.equal(canInstall("admin", "admins"), true);
  assert.equal(canInstall("editor", "admins"), false);
  assert.equal(canInstall("editor", "editors"), true);
  assert.equal(canInstall("viewer", "editors"), false);
  assert.equal(canInstall("stranger", "editors"), false);
});

test("sameSettings", () => {
  assert.equal(sameSettings({ install_policy: "admins", debug_policy: "off" }, { install_policy: "admins", debug_policy: "off" }), true);
  assert.equal(sameSettings({ install_policy: "admins", debug_policy: "off" }, { install_policy: "admins", debug_policy: "admins" }), false);
});

test("lifetimeChoices never offer more than the server allows", () => {
  assert.deepEqual(lifetimeChoices(168), [1, 24, 72, 168]);
  assert.deepEqual(lifetimeChoices(48), [1, 24, 48]);
  assert.deepEqual(lifetimeChoices(0), []);
});

test("hoursLeft rounds up and stops at zero", () => {
  const now = Date.parse("2030-01-01T00:00:00Z");
  assert.equal(hoursLeft({ expires_at: "2030-01-01T01:30:00Z" }, now), 2);
  assert.equal(hoursLeft({ expires_at: "2029-12-31T00:00:00Z" }, now), 0);
});

test("shellQuote quotes what the shell would split", () => {
  assert.equal(shellQuote("https://mercury.example:8080"), "https://mercury.example:8080");
  assert.equal(shellQuote("my plugin.wasm"), "'my plugin.wasm'");
  assert.equal(shellQuote("it's"), `'it'\\''s'`);
});

test("debugCommands", () => {
  const c = debugCommands("https://m.example", "mdk-abc", "build/out file.wasm");
  assert.equal(c.once, "mercuryctl plugin debug -url https://m.example -key mdk-abc 'build/out file.wasm'");
  assert.equal(c.watch, "mercuryctl plugin debug -url https://m.example -key mdk-abc -watch 'build/out file.wasm'");
});

test("statusClass and humanBytes", () => {
  assert.equal(statusClass(200), "ok");
  assert.equal(statusClass(404), "warn");
  assert.equal(statusClass(502), "bad");
  assert.equal(humanBytes(500), "500 B");
  assert.equal(humanBytes(2048), "2.0 KB");
  assert.equal(humanBytes(5 * 1024 * 1024), "5.0 MB");
});
