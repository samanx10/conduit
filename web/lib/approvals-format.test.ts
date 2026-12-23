import assert from "node:assert/strict";
import { test } from "node:test";

import {
  approvalsHref,
  approvalsQuery,
  executionSummary,
  expiresIn,
  parseApprovalsParams,
  prettyArgs,
} from "./approvals-format.ts";

test("view and cursor are parsed defensively", () => {
  assert.deepEqual(parseApprovalsParams({}), { view: "pending", cursor: undefined });
  assert.deepEqual(parseApprovalsParams({ view: "history", cursor: "42" }), { view: "history", cursor: "42" });
  assert.deepEqual(parseApprovalsParams({ view: ["history", "x"] }), { view: "history", cursor: undefined });
  assert.deepEqual(parseApprovalsParams({ view: "all", cursor: "0" }), { view: "pending", cursor: undefined });
  assert.equal(parseApprovalsParams({ cursor: "12; drop" }).cursor, undefined);
});

test("each view asks the gateway for the right statuses", () => {
  assert.equal(approvalsQuery("pending"), "?status=pending&limit=25");
  assert.equal(approvalsQuery("history", "9"), "?status=decided&limit=25&cursor=9");
  assert.equal(approvalsHref("pending"), "/app/approvals");
  assert.equal(approvalsHref("history", "9"), "/app/approvals?view=history&cursor=9");
});

test("expiry reads as time left", () => {
  const now = new Date("2026-12-21T10:00:00Z");
  assert.equal(expiresIn("2026-12-22T09:30:00Z", now), "in 23 h");
  assert.equal(expiresIn("2026-12-21T10:12:30Z", now), "in 12 min");
  assert.equal(expiresIn("2026-12-21T10:00:20Z", now), "in under a minute");
  assert.equal(expiresIn("2026-12-25T10:00:00Z", now), "in 4 days");
  assert.equal(expiresIn("2026-12-21T09:00:00Z", now), "expired");
  assert.equal(expiresIn("not a date", now), "expired");
});

test("args are shown exactly, indented", () => {
  assert.equal(prettyArgs({ email: "a@b.c", reason: "x" }), '{\n  "email": "a@b.c",\n  "reason": "x"\n}');
  assert.equal(prettyArgs(null), "{}");
});

test("the execution summary never claims a run that did not happen", () => {
  assert.equal(executionSummary({ status: "rejected", executed_at: null, error: null }), "Never ran: rejected.");
  assert.match(executionSummary({ status: "expired", executed_at: null, error: null }), /Never ran/);
  assert.match(executionSummary({ status: "approved", executed_at: null, error: null }), /no execution was recorded/);
  assert.equal(executionSummary({ status: "approved", executed_at: "t", error: null }), "Ran once.");
  assert.match(executionSummary({ status: "approved", executed_at: "t", error: "NOT_FOUND" }), /NOT_FOUND/);
  assert.match(executionSummary({ status: "approved", executed_at: "t", error: "REVOKED" }), /^Never ran: .*REVOKED/);
  assert.match(executionSummary({ status: "approved", executed_at: "t", error: "UNAVAILABLE" }), /^Never ran/);
});
