import assert from "node:assert/strict";
import { test } from "node:test";
import { canBeScan, documentErrorCode, reasonSentence } from "./uploadModel.ts";

test("only pdf and pictures can be scans", () => {
  assert.equal(canBeScan("a.PDF"), true);
  assert.equal(canBeScan("photo.jpeg"), true);
  assert.equal(canBeScan("notes.txt"), false);
  assert.equal(canBeScan("noext"), false);
});

test("no text in a text file has its own message", () => {
  assert.equal(documentErrorCode("no_text", "whitespace.txt"), "no_text_plain");
  assert.equal(documentErrorCode("no_text", "scan.pdf"), "no_text");
  assert.equal(documentErrorCode("damaged", "a.txt"), "damaged");
});

test("a reason becomes a sentence", () => {
  assert.equal(reasonSentence("the file is empty"), "The file is empty.");
  assert.equal(reasonSentence("файл пустой."), "Файл пустой.");
  assert.equal(reasonSentence(""), "");
});
