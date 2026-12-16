import assert from "node:assert/strict";
import { test } from "node:test";
import { brandVars, inkOn, logoProblem, MAX_LOGO_BYTES, normalizeHex, showLabel } from "./brandModel.ts";

test("hex colours are checked and normalised", () => {
  assert.equal(normalizeHex("#ABCDEF"), "#abcdef");
  assert.equal(normalizeHex(" #1a2 "), "#11aa22");
  for (const bad of ["", "red", "#12", "#12345", "#1234567", "123456", "#gggggg", "rgb(1,2,3)"]) assert.equal(normalizeHex(bad), null, bad);
});

test("text colour follows the brand colour", () => {
  assert.equal(inkOn("#000000"), "#ffffff");
  assert.equal(inkOn("#0e7490"), "#ffffff");
  assert.equal(inkOn("#ffffff"), "#1a1a1a");
  assert.equal(inkOn("#f0ae47"), "#1a1a1a");
  assert.equal(inkOn("nonsense"), "#ffffff");
});

test("a brand colour becomes page variables, nothing else does", () => {
  assert.deepEqual(brandVars({ accent_hex: "#0A0B0C" }), { "--accent": "#0a0b0c", "--accent-ink": "#ffffff" });
  assert.deepEqual(brandVars({}), {});
  assert.deepEqual(brandVars(null), {});
  assert.deepEqual(brandVars({ accent_hex: "url(javascript:1)" }), {});
});

test("logo files are screened like the server does", () => {
  const f = (name: string, type: string, size: number) => ({ name, type, size });
  assert.equal(logoProblem(f("a.png", "image/png", 100)), null);
  assert.equal(logoProblem(f("a.svg", "image/svg+xml", 100)), null);
  assert.equal(logoProblem(f("a.webp", "image/webp", 100)), null);
  assert.equal(logoProblem(f("A.JPG", "", 100)), null, "a browser may leave the type empty");
  assert.equal(logoProblem(f("a.png", "image/png", MAX_LOGO_BYTES)), null);
  assert.equal(logoProblem(f("a.png", "image/png", MAX_LOGO_BYTES + 1)), "too_large");
  assert.equal(logoProblem(f("a.png", "image/png", 0)), "empty");
  assert.equal(logoProblem(f("a.gif", "image/gif", 100)), "type");
  assert.equal(logoProblem(f("a.exe", "application/octet-stream", 100)), "type");
});

test("the label shows unless the server says to hide it", () => {
  assert.equal(showLabel({ hide_label: true }, true), false);
  assert.equal(showLabel({ hide_label: false }, true), true);
  assert.equal(showLabel({ hide_label: false }, false), true, "the merged server answer already holds the app's switch");
  assert.equal(showLabel(undefined, false), false);
  assert.equal(showLabel(undefined, true), true);
});
