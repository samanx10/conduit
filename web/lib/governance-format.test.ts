import assert from "node:assert/strict";
import { test } from "node:test";

import {
  auditQuery,
  formatMicros,
  mcpConfigSnippet,
  orderedStages,
  overheadMicros,
  parseAuditFilters,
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

test("the MCP snippet never contains a secret", () => {
  const { config, token } = mcpConfigSnippet("http://localhost:8001/", "agt_abc");
  assert.match(config, /"url": "http:\/\/localhost:8001\/mcp"/);
  assert.match(token, /client_id=agt_abc/);
  assert.match(token, /\$CONDUIT_CLIENT_SECRET/);
  assert.doesNotMatch(config + token, /cs_/);
});
