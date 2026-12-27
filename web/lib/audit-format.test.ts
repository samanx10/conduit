import assert from "node:assert/strict";
import { test } from "node:test";

import {
  actionLabel,
  auditHref,
  exportHref,
  gatewayAdminQuery,
  gatewayAuditQuery,
  isFiltered,
  parseAuditFilters,
  repeatLabel,
  resolveRange,
  retentionLabel,
  toLocalInput,
  toRfc3339,
  withFilters,
} from "./audit-format.ts";

const AGENT = "28f57f4d-a1af-4ae9-bc5b-08dd5b334b0c";
const CALL = "6f1c2a7e-1111-4222-8333-944455556666";
const NOW = Date.parse("2026-12-23T12:00:00Z");

function query(href: string): Record<string, string> {
  return Object.fromEntries(new URL(href, "http://x").searchParams);
}

test("every filter survives a round trip through the page URL", () => {
  const cases = [
    { view: "calls" as const },
    {
      view: "calls" as const,
      agent_id: AGENT,
      tool: "reset_password",
      decision: "EXPIRED",
      trace_id: "run-42:step-3",
      call_id: CALL,
      actor: "agent:" + AGENT,
      range: "1h" as const,
      system: true,
      cursor: "1200",
    },
    { view: "calls" as const, range: "custom" as const, since: "2026-12-20T00:00:00Z", until: "2026-12-21T06:30:00Z" },
    { view: "admin" as const, action: "grant.", target_type: "agent", target_id: AGENT, range: "7d" as const },
  ];
  for (const filters of cases) {
    assert.deepEqual(parseAuditFilters(query(auditHref(filters))), filters, auditHref(filters));
  }
  assert.equal(auditHref({ view: "calls" }), "/app/audit");
});

test("malformed filters are dropped, not passed to the gateway", () => {
  assert.deepEqual(
    parseAuditFilters({
      view: "everything",
      agent_id: "not-a-uuid",
      tool: "DROP TABLE",
      decision: "MAYBE",
      call_id: "123",
      trace_id: "has space",
      range: "1y",
      cursor: "0",
      action: "grant.add; x",
      system: "yes",
    }),
    { view: "calls" },
  );
  // Custom with nothing usable is no range at all.
  assert.deepEqual(parseAuditFilters({ range: "custom", since: "yesterday" }), { view: "calls" });
  // Dates with no range picked are a custom range; a preset wins over stale dates.
  assert.equal(parseAuditFilters({ since: "2026-12-23T10:00" }).range, "custom");
  assert.deepEqual(parseAuditFilters({ range: "1h", since: "2026-12-23T10:00" }), { view: "calls", range: "1h" });
  assert.equal(parseAuditFilters({ call_id: CALL.toUpperCase() }).call_id, CALL);
});

test("dates from a datetime-local input read as UTC", () => {
  assert.equal(toRfc3339("2026-12-23T10:00"), "2026-12-23T10:00:00Z");
  assert.equal(toRfc3339("2026-12-23T10:00:00+05:30"), "2026-12-23T04:30:00Z");
  assert.equal(toRfc3339("soon"), undefined);
  assert.equal(toLocalInput("2026-12-23T10:00:00Z"), "2026-12-23T10:00");
  assert.equal(toLocalInput(undefined), "");
  const parsed = parseAuditFilters({ range: "custom", since: "2026-12-23T10:00" });
  assert.deepEqual(parsed, { view: "calls", range: "custom", since: "2026-12-23T10:00:00Z" });
});

test("presets count back from now; custom passes through", () => {
  assert.deepEqual(resolveRange({ view: "calls", range: "15m" }, NOW), { since: "2026-12-23T11:45:00.000Z" });
  assert.deepEqual(resolveRange({ view: "calls", range: "7d" }, NOW), { since: "2026-12-16T12:00:00.000Z" });
  assert.deepEqual(resolveRange({ view: "calls", range: "custom", until: "2026-12-01T00:00:00Z" }, NOW), {
    since: undefined,
    until: "2026-12-01T00:00:00Z",
  });
  assert.deepEqual(resolveRange({ view: "calls" }, NOW), {});
});

test("the gateway query hides system tools unless asked and resolves the range", () => {
  const q = query(`/v1/audit${gatewayAuditQuery({ view: "calls", call_id: CALL, range: "1h" }, { limit: "50" }, NOW)}`);
  assert.deepEqual(q, { call_id: CALL, since: "2026-12-23T11:00:00.000Z", hide_system: "1", limit: "50" });
  assert.equal(gatewayAuditQuery({ view: "calls", system: true }), "");
  const admin = query(`/v1/audit/admin${gatewayAdminQuery({ view: "admin", action: "policy.", tool: "ignored" })}`);
  assert.deepEqual(admin, { action: "policy." });
});

test("the export link carries the page's filters, not resolved times", () => {
  const href = exportHref({ view: "calls", decision: "DENIED", range: "24h" }, "csv");
  assert.equal(href, "/api/audit/export?decision=DENIED&range=24h&format=csv");
});

test("changing a filter starts from the newest page", () => {
  assert.deepEqual(withFilters({ view: "calls", cursor: "9", tool: "x" }, { tool: "y" }), {
    view: "calls",
    cursor: undefined,
    tool: "y",
  });
  assert.equal(isFiltered({ view: "calls", system: true }), false);
  assert.equal(isFiltered({ view: "calls", call_id: CALL }), true);
  assert.equal(isFiltered({ view: "admin", action: "grant." }), true);
});

test("labels are plain", () => {
  assert.equal(repeatLabel(0), null);
  assert.equal(repeatLabel(1), "and 1 more identical poll");
  assert.equal(repeatLabel(1200), "and 1,200 more identical polls");
  assert.equal(repeatLabel(1, "withdraw_call"), "and 1 more identical request");
  assert.equal(repeatLabel(3, "withdraw_call"), "and 3 more identical requests");
  assert.equal(actionLabel("grant.add"), "Granted a tool");
  assert.equal(actionLabel("config.apply"), "Applied a config file");
  assert.equal(actionLabel("agent.unmanage"), "Stopped managing an agent in code");
  assert.equal(actionLabel("something.new"), "something.new");
  assert.equal(retentionLabel(null), "Forever");
  assert.equal(retentionLabel(90), "90 days");
  assert.equal(retentionLabel(365), "1 year");
  assert.equal(retentionLabel(730), "2 years");
});
