import { test } from "node:test";
import assert from "node:assert/strict";
import { clampPercent, jobActive, pickJob, pollDelay, specProblem } from "./model.ts";

test("specProblem accepts names with extras and version specifiers", () => {
  for (const ok of ["pandas", " numpy>=1.26,<3 ", "requests[socks]==2.32.3", "Pillow~=10.0", "scikit_learn", "ruamel.yaml==0.18.*", "a"]) {
    assert.equal(specProblem(ok), "", ok);
  }
});

test("specProblem refuses what the server refuses", () => {
  assert.equal(specProblem("  "), "empty");
  assert.equal(specProblem("--index-url=http://x"), "option");
  assert.equal(specProblem("-r requirements.txt"), "option");
  assert.equal(specProblem("https://example.com/x.whl"), "url");
  assert.equal(specProblem("pkg @ https://example.com/x.whl"), "url");
  assert.equal(specProblem("pkg; os_name == 'nt'"), "url");
  assert.equal(specProblem("./local"), "name");
  assert.equal(specProblem("_pkg"), "name");
  assert.equal(specProblem("pkg=="), "version");
  assert.equal(specProblem("pkg>>1"), "version");
  assert.equal(specProblem("pkg[a,]"), "name");
  assert.equal(specProblem("x".repeat(201)), "long");
});

test("pollDelay is quick while something is going on", () => {
  assert.equal(pollDelay({ state: "installing" }, []), 1500);
  assert.equal(pollDelay({ state: "ready" }, [{ state: "done" }, { state: "running" }]), 1500);
  assert.equal(pollDelay({ state: "ready" }, [{ state: "done" }, { state: "failed" }]), 8000);
  assert.equal(pollDelay(undefined, []), 8000);
});

test("pickJob prefers the chosen job, then a running one, then the newest", () => {
  const jobs = [
    { id: "3", state: "done" as const },
    { id: "2", state: "running" as const },
    { id: "1", state: "failed" as const },
  ];
  assert.equal(pickJob(jobs, "1")?.id, "1");
  assert.equal(pickJob(jobs, "gone")?.id, "2");
  assert.equal(pickJob(jobs, null)?.id, "2");
  assert.equal(pickJob(jobs.filter((j) => j.id !== "2"), null)?.id, "3");
  assert.equal(pickJob([], null), undefined);
  assert.equal(jobActive({ state: "queued" }), true);
});

test("clampPercent keeps a progress bar in range", () => {
  assert.equal(clampPercent(-4), 0);
  assert.equal(clampPercent(61.6), 62);
  assert.equal(clampPercent(250), 100);
  assert.equal(clampPercent(NaN), 0);
});
