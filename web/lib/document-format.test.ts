import assert from "node:assert/strict";
import { test } from "node:test";

import {
  aclLabel,
  canReingest,
  formatBytes,
  hasOpenWork,
  isTeamSlug,
  qualitySummary,
  type SampleLoad,
  sampleProgress,
  usageLines,
} from "./document-format.ts";

test("formatBytes uses binary units", () => {
  assert.equal(formatBytes(0), "0 bytes");
  assert.equal(formatBytes(1), "1 byte");
  assert.equal(formatBytes(1536), "1.5 KB");
  assert.equal(formatBytes(20 * 1024 * 1024), "20 MB");
  assert.equal(formatBytes(1 << 30), "1 GB");
});

test("usageLines warn from 80% and at the cap", () => {
  const lines = usageLines({ documents: 410, bytes: 100, max_documents: 500, max_bytes: 1 << 30 }, { per_hour: 30, remaining: 0 });
  assert.deepEqual(
    lines.map((l) => [l.label, l.tone]),
    [
      ["410 of 500 documents", "near"],
      ["100 bytes of 1 GB", "ok"],
      ["0 of 30 uploads left this hour", "full"],
    ],
  );
  const uncapped = usageLines({ documents: 1, bytes: 2048, max_documents: 0, max_bytes: 0 }, null);
  assert.deepEqual(
    uncapped.map((l) => l.label),
    ["1 document", "2 KB stored"],
  );
});

test("sampleProgress follows a load from queued to done", () => {
  const load = (over: Partial<SampleLoad>): SampleLoad => ({
    status: "queued",
    job_id: 1,
    error: null,
    requested_at: null,
    expected: null,
    documents: { pending: 0, ingesting: 0, ready: 0, failed: 0 },
    ...over,
  });
  assert.equal(sampleProgress(null).working, false);
  assert.equal(sampleProgress(load({ status: "none", job_id: null })).working, false);
  assert.equal(sampleProgress(load({})).working, true);
  const midway = sampleProgress(load({ status: "done", expected: 12, documents: { pending: 5, ingesting: 1, ready: 6, failed: 0 } }));
  assert.equal(midway.working, true);
  assert.equal(midway.finished, false);
  assert.equal(midway.message, "6 of 12 sample documents ready…");
  const done = sampleProgress(load({ status: "done", expected: 12, documents: { pending: 0, ingesting: 0, ready: 12, failed: 0 } }));
  assert.equal(done.finished, true);
  assert.equal(done.message, "12 sample documents ready.");
  const partly = sampleProgress(load({ status: "done", expected: 12, documents: { pending: 0, ingesting: 0, ready: 11, failed: 1 } }));
  assert.match(partly.message, /11 of 12 .* 1 failed/);
  const failed = sampleProgress(load({ status: "failed", error: "the sample corpus is not installed with this worker" }));
  assert.equal(failed.working, false);
  assert.match(failed.message, /not installed/);
});

test("quality, ACL and job helpers", () => {
  assert.equal(aclLabel([]), "Everyone");
  assert.equal(aclLabel(["hr", "security"]), "hr, security");
  assert.deepEqual(qualitySummary({ status: "ready", error: null, job_error: null, quality: { warnings: ["a", "b", "c"] } }), { text: "a", more: 2 });
  assert.deepEqual(qualitySummary({ status: "ready", error: null, job_error: null, quality: null }), { text: "Clean", more: 0 });
  assert.deepEqual(qualitySummary({ status: "failed", error: "extraction timed out after 300 s", job_error: null, quality: null }), {
    text: "extraction timed out after 300 s",
    more: 0,
  });
  assert.equal(canReingest({ job_status: "failed" }), true);
  assert.equal(canReingest({ job_status: "running" }), false);
  assert.equal(hasOpenWork([{ status: "ready", job_status: "done" }]), false);
  assert.equal(hasOpenWork([{ status: "pending", job_status: "queued" }]), true);
  assert.equal(isTeamSlug("hr"), true);
  assert.equal(isTeamSlug("Human Resources"), false);
  assert.equal(isTeamSlug("-x"), false);
});
