import assert from "node:assert/strict";
import { test } from "node:test";

import { apiKeyExamples, decisionTiles, formatBytes, type Overview, progressLabel, setupSteps, usageLine, usageRatio } from "./workspace-format.ts";

const empty: Overview = {
  documents: { total: 0, ready: 0, processing: 0, failed: 0 },
  agents: { active: 0, revoked: 0, called_24h: 0 },
  grants: 0,
  calls_24h: {},
  first_call_at: null,
  first_decision_at: null,
  pending_approvals: 0,
  recent: [],
};

test("a new workspace has every step open, in order", () => {
  const steps = setupSteps(empty);
  assert.deepEqual(
    steps.map((s) => s.id),
    ["documents", "agent", "grant", "call", "decision"],
  );
  assert.ok(steps.every((s) => !s.done));
  assert.equal(progressLabel(steps), "0 of 5 done");
});

test("steps tick from data, with what is happening now", () => {
  const steps = setupSteps({
    ...empty,
    documents: { total: 3, ready: 0, processing: 3, failed: 0 },
    agents: { active: 1, revoked: 0, called_24h: 1 },
    grants: 2,
    first_call_at: "2026-12-23T10:00:00Z",
    pending_approvals: 1,
  });
  const byId = Object.fromEntries(steps.map((s) => [s.id, s]));
  assert.equal(byId.documents.done, false);
  assert.match(byId.documents.detail, /3 processing/);
  assert.ok(byId.agent.done && byId.grant.done && byId.call.done);
  assert.equal(byId.decision.done, false);
  assert.match(byId.decision.detail, /1 waiting/);
  assert.equal(progressLabel(steps), "3 of 5 done");
  assert.equal(progressLabel(setupSteps({ ...empty, documents: { ...empty.documents, ready: 1 }, agents: { ...empty.agents, active: 1 }, grants: 1, first_call_at: "x", first_decision_at: "y" })), "All set");
});

test("decision tiles always show allowed, denied and held, others when non-zero", () => {
  assert.deepEqual(
    decisionTiles({}).map((t) => [t.code, t.count]),
    [
      ["ALLOWED", 0],
      ["DENIED", 0],
      ["PENDING_APPROVAL", 0],
    ],
  );
  assert.deepEqual(
    decisionTiles({ ALLOWED: 4, ERROR: 1 }).map((t) => t.code),
    ["ALLOWED", "DENIED", "PENDING_APPROVAL", "ERROR"],
  );
});

test("usage reads against caps", () => {
  assert.equal(usageLine({ used: 3, cap: 500 }, "count"), "3 of 500");
  assert.equal(usageLine({ used: 3, cap: null }, "count"), "3 (no limit)");
  assert.equal(usageLine({ used: 5 * 1024 * 1024, cap: 1024 ** 3 }, "bytes"), "5 MB of 1 GB");
  assert.equal(usageRatio({ used: 250, cap: 500 }), 0.5);
  assert.equal(usageRatio({ used: 900, cap: 500 }), 1);
  assert.equal(usageRatio({ used: 9, cap: null }), 0);
  assert.equal(formatBytes(512), "512 B");
  assert.equal(formatBytes(1536), "1.5 KB");
});

test("key examples use the gateway URL and the key, in bash and PowerShell", () => {
  const ex = apiKeyExamples("https://gw.example/", "cdk_x_y");
  assert.match(ex.bash, /^export CONDUIT_API_KEY='cdk_x_y'\ncurl -s https:\/\/gw\.example\/v1\/agents/);
  assert.match(ex.pwsh, /\$env:CONDUIT_API_KEY = 'cdk_x_y'/);
  assert.match(ex.pwsh, /Invoke-RestMethod https:\/\/gw\.example\/v1\/agents/);
});
