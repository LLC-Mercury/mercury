import { test } from "node:test";
import assert from "node:assert/strict";
import {
  canAddTag,
  cleanTagName,
  filterApps,
  formatAuthor,
  formatIds,
  knownIds,
  matchesAuthor,
  matchesTags,
  parseAuthor,
  parseIds,
  suggest,
  tagsOf,
  toggleId,
} from "./tagModel.ts";

test("parseIds and formatIds round-trip the tags parameter", () => {
  assert.deepEqual(parseIds("a, b,,a ,c"), ["a", "b", "c"]);
  assert.deepEqual(parseIds(null), []);
  assert.equal(formatIds(["a", "b"]), "a,b");
  assert.equal(formatIds([]), null);
});

test("author parameter: absent and 'all' mean everyone", () => {
  assert.equal(parseAuthor(null), "all");
  assert.equal(parseAuthor("all"), "all");
  assert.equal(parseAuthor("me"), "me");
  assert.equal(parseAuthor("acc-1"), "acc-1");
  assert.equal(formatAuthor("all"), null);
  assert.equal(formatAuthor("me"), "me");
});

test("toggleId adds and removes", () => {
  assert.deepEqual(toggleId(["a"], "b"), ["a", "b"]);
  assert.deepEqual(toggleId(["a", "b"], "a"), ["b"]);
});

test("an app matches when it has any chosen tag", () => {
  assert.equal(matchesTags(["x", "y"], []), true);
  assert.equal(matchesTags(undefined, []), true);
  assert.equal(matchesTags(["x", "y"], ["y", "z"]), true);
  assert.equal(matchesTags(["x"], ["y", "z"]), false);
  assert.equal(matchesTags(undefined, ["y"]), false);
  assert.equal(matchesTags([], ["y"]), false);
});

test("author filter: all, me, one member; unknown makers match only everyone", () => {
  assert.equal(matchesAuthor(undefined, "all", "me1"), true);
  assert.equal(matchesAuthor(undefined, "me", "me1"), false);
  assert.equal(matchesAuthor("me1", "me", "me1"), true);
  assert.equal(matchesAuthor("bob", "me", "me1"), false);
  assert.equal(matchesAuthor("me1", "me", ""), false); // me not known yet
  assert.equal(matchesAuthor("bob", "bob", "me1"), true);
  assert.equal(matchesAuthor("bob", "ann", "me1"), false);
});

test("filterApps combines tags and author", () => {
  const apps = [
    { id: "1", tag_ids: ["a"], created_by: "me1" },
    { id: "2", tag_ids: ["a", "b"], created_by: "bob" },
    { id: "3", tag_ids: [], created_by: "me1" },
    { id: "4" },
  ];
  const ids = (r: { id: string }[]) => r.map((x) => x.id);
  assert.deepEqual(ids(filterApps(apps, { tags: [], author: "all", me: "me1" })), ["1", "2", "3", "4"]);
  assert.deepEqual(ids(filterApps(apps, { tags: ["a"], author: "all", me: "me1" })), ["1", "2"]);
  assert.deepEqual(ids(filterApps(apps, { tags: ["a", "b"], author: "me", me: "me1" })), ["1"]);
  assert.deepEqual(ids(filterApps(apps, { tags: [], author: "bob", me: "me1" })), ["2"]);
});

test("knownIds drops tags that no longer exist", () => {
  assert.deepEqual(knownIds(["a", "gone", "b"], [{ id: "a", name: "A" }, { id: "b", name: "B" }]), ["a", "b"]);
});

test("suggest: filters by name and offers create only for a new valid name", () => {
  const tags = [
    { id: "1", name: "Support" },
    { id: "2", name: "Sales" },
  ];
  assert.deepEqual(suggest(tags, "su").matches.map((t) => t.id), ["1"]);
  assert.equal(suggest(tags, "su").create, "su");
  assert.equal(suggest(tags, "  SUPPORT ").create, null); // exists, whatever the case
  assert.equal(suggest(tags, "  new   tag ").create, "new tag");
  assert.equal(suggest(tags, "").create, null);
  assert.equal(suggest(tags, "x".repeat(33)).create, null);
  assert.equal(suggest(tags, "x".repeat(32)).create, "x".repeat(32));
  assert.equal(suggest(tags, "fresh", true).create, null); // the orbit is full
});

test("limits and helpers", () => {
  assert.equal(canAddTag(9), true);
  assert.equal(canAddTag(10), false);
  assert.equal(cleanTagName("  a   b "), "a b");
  assert.deepEqual(tagsOf({ tag_ids: ["2", "gone"] }, [{ id: "1", name: "A" }, { id: "2", name: "B" }]).map((t) => t.id), ["2"]);
});
