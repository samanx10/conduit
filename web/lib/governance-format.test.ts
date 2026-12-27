import assert from "node:assert/strict";
import { test } from "node:test";

import {
  auditQuery,
  callCountsLabel,
  daysLeft,
  exampleArgs,
  exampleCall,
  grantBlockedReason,
  lastSeen,
  formatMicros,
  orderedStages,
  overheadMicros,
  parseAuditFilters,
  parseGroups,
  toggleGroup,
  unknownGroups,
  schemaFields,
  suppressedLabel,
} from "./governance-format.ts";

test("formatMicros picks the unit", () => {
  assert.equal(formatMicros(412), "412 µs");
  assert.equal(formatMicros(1840), "1.84 ms");
  assert.equal(formatMicros(1_200_000), "1.20 s");
});

test("stages come back in pipeline order and overhead excludes execute", () => {
  const stages = { audit: 300, execute: 900, authenticate: 200, grant: 50, tenant: 1, weird: 5 };
  assert.deepEqual(
    orderedStages(stages).map(([name]) => name),
    ["authenticate", "tenant", "grant", "execute", "audit", "weird"],
  );
  assert.equal(overheadMicros(stages), 556);
});

test("the per-agent limit sorts right after tenant", () => {
  assert.deepEqual(
    orderedStages({ grant: 1, agent_rate_limit: 2, tenant: 3 }).map(([name]) => name),
    ["tenant", "agent_rate_limit", "grant"],
  );
});

test("a summarised refusal says how many more it stands for", () => {
  assert.equal(suppressedLabel(0), null);
  assert.equal(suppressedLabel(undefined), null);
  assert.equal(suppressedLabel(1), "and 1 more like this");
  assert.equal(suppressedLabel(1234), "and 1,234 more like this");
});

test("audit filters are parsed defensively and round-trip to a query", () => {
  const filters = parseAuditFilters({
    decision: ["DENIED", "ALLOWED"],
    tool: "  lookup_user ",
    trace_id: "",
    other: "ignored",
    agent_id: "x".repeat(500),
  });
  assert.equal(filters.decision, "DENIED");
  assert.equal(filters.tool, "lookup_user");
  assert.equal(filters.trace_id, undefined);
  assert.equal(filters.agent_id?.length, 128);
  assert.equal(auditQuery({ decision: "DENIED", tool: "lookup_user" }), "?tool=lookup_user&decision=DENIED");
  assert.equal(auditQuery({}), "");
});

test("last seen prefers the last call, then the last token", () => {
  assert.equal(lastSeen({ last_call_at: "b", last_token_at: "a" }), "b");
  assert.equal(lastSeen({ last_call_at: null, last_token_at: "a" }), "a");
  assert.equal(lastSeen({ last_call_at: null, last_token_at: null }), null);
});

test("call counts read as a sentence", () => {
  assert.equal(callCountsLabel(undefined), "No calls in 24 h");
  assert.equal(callCountsLabel({ allowed: 0, denied: 0, held: 0 }), "No calls in 24 h");
  assert.equal(callCountsLabel({ allowed: 1200, denied: 3, held: 0 }), "1,200 allowed · 3 denied");
  assert.equal(callCountsLabel({ allowed: 1, denied: 0, held: 2 }), "1 allowed · 0 denied · 2 held");
});

test("groups are split, trimmed and deduped", () => {
  assert.deepEqual(parseGroups(" hr, finance\nhr,, "), ["hr", "finance"]);
  assert.deepEqual(parseGroups(""), []);
});

test("group toggles add and remove one slug, keeping the rest", () => {
  assert.equal(toggleGroup("", "hr"), "hr");
  assert.equal(toggleGroup("hr, finance", "it"), "hr, finance, it");
  assert.equal(toggleGroup("hr, finance", "hr"), "finance");
  assert.equal(toggleGroup(" hr,,hr ", "finance"), "hr, finance");
});

test("groups the workspace doesn't have are named", () => {
  assert.deepEqual(unknownGroups(["hr", "sales", "it"], ["hr", "it"]), ["sales"]);
  assert.deepEqual(unknownGroups([], []), []);
});

test("an edit keeps groups the agent already has, even ones the workspace lacks", () => {
  // A config file set "it" before anyone made the group in Settings: renaming the agent must still work.
  assert.deepEqual(unknownGroups(["it"], [], ["it"]), []);
  assert.deepEqual(unknownGroups(["it", "sales"], ["hr"], ["it"]), ["sales"]);
});

test("days left on a key", () => {
  const now = new Date("2026-12-23T00:00:00Z");
  assert.equal(daysLeft("2027-01-22T00:00:00Z", now), 30);
  assert.equal(daysLeft("2026-12-22T12:00:00Z", now), -1);
});

const RESET = {
  type: "object",
  properties: {
    email: { type: "string", minLength: 3, maxLength: 254, pattern: "^[^@\\s]+@[^@\\s]+$" },
    reason: { type: "string", minLength: 1, maxLength: 300 },
    limit: { type: "integer", minimum: 1, maximum: 20 },
    mode: { type: "string", enum: ["fast", "slow"] },
  },
  required: ["email", "reason", "mode"],
};

test("schema fields read as rules", () => {
  assert.deepEqual(schemaFields(RESET), [
    { name: "email", type: "string", required: true, rules: "up to 254 characters, matches ^[^@\\s]+@[^@\\s]+$" },
    { name: "reason", type: "string", required: true, rules: "up to 300 characters" },
    { name: "limit", type: "integer", required: false, rules: "1 to 20" },
    { name: "mode", type: "string", required: true, rules: 'one of "fast", "slow"' },
  ]);
  assert.deepEqual(schemaFields(null), []);
});

test("example arguments fill the required fields only", () => {
  assert.deepEqual(exampleArgs(RESET), { email: "dana.lee@acme.example", reason: "Locked out after a phone change", mode: "fast" });
  assert.deepEqual(exampleArgs({ properties: { n: { type: "integer", minimum: 3 }, s: { type: "string" } }, required: ["n", "s"] }), {
    n: 3,
    s: "…",
  });
  const call = JSON.parse(exampleCall("reset_password", RESET));
  assert.equal(call.method, "tools/call");
  assert.equal(call.params.name, "reset_password");
});

test("a grant cell says why it is locked", () => {
  const ok = { available: true, enabled: true };
  assert.equal(grantBlockedReason(ok, false, true), null);
  assert.equal(grantBlockedReason(ok, false, false), "Changing grants needs the admin role");
  assert.equal(grantBlockedReason({ available: false, enabled: true }, false, true), "This gateway doesn't implement this tool");
  assert.equal(grantBlockedReason({ available: true, enabled: false }, false, true), "This tool is turned off for every workspace");
  assert.equal(grantBlockedReason({ available: false, enabled: false }, true, true), null, "an existing grant can be removed");
});
