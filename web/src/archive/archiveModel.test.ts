import assert from "node:assert/strict";
import { test } from "node:test";
import { archiveFileName, fileSize, needsWarning, recordCount, settingsChanged, shortHash, sortFiles, type ArchiveFile } from "./archiveModel.ts";

const file = (day: string, part = 1): ArchiveFile => ({
  id: `${day}-${part}`, day, part, size: 1, sha256: "a".repeat(64), conversations: 0, messages: 2, flow_runs: 1, node_runs: 3,
  tokens_in: 0, tokens_out: 0, cost_micros: 0, state: "complete", created_at: "",
});

test("sizes read like a file manager", () => {
  assert.equal(fileSize(0), "0 B");
  assert.equal(fileSize(1023), "1023 B");
  assert.equal(fileSize(1536), "1.5 KB");
  assert.equal(fileSize(10 * 1024), "10 KB");
  assert.equal(fileSize(5 * 1024 * 1024), "5 MB");
  assert.equal(fileSize(3 * 1024 ** 3), "3 GB");
});

test("records are messages and runs", () => {
  assert.equal(recordCount(file("2026-01-01")), 3);
});

test("file names and order", () => {
  assert.equal(archiveFileName(file("2026-01-05")), "mercury-logs-2026-01-05.jsonl.gz");
  assert.equal(archiveFileName(file("2026-01-05", 2)), "mercury-logs-2026-01-05-part2.jsonl.gz");
  const sorted = sortFiles([file("2026-01-01"), file("2026-01-03"), file("2026-01-03", 2), file("2026-01-02")]);
  assert.deepEqual(sorted.map((f) => f.id), ["2026-01-03-2", "2026-01-03-1", "2026-01-02-1", "2026-01-01-1"]);
});

test("settings changes and warnings", () => {
  assert.equal(settingsChanged({ live_days: 0, archive_days: 0 }, { live_days: 0, archive_days: 0 }), false);
  assert.equal(settingsChanged({ live_days: 30, archive_days: 0 }, { live_days: 90, archive_days: 0 }), true);
  assert.equal(settingsChanged({ live_days: 30, archive_days: 0 }, { live_days: 30, archive_days: 365 }), true);
  assert.equal(needsWarning(0), false);
  assert.equal(needsWarning(30), true);
  assert.equal(shortHash("abcdef0123456789"), "abcdef012345");
  assert.equal(shortHash("abc"), "abc");
});
