import assert from "node:assert/strict";
import { test } from "node:test";

import {
  approvalsHref,
  approvalsQuery,
  auditTrailHref,
  badgeLabel,
  callerLabel,
  callerProduct,
  countdown,
  deciderLabel,
  decisionToast,
  effectLine,
  executionSummary,
  expiresIn,
  inboxKey,
  newSinceRender,
  parseApprovalsParams,
  prettyArgs,
  safeHttpUrl,
  selfApprovalNote,
  titleWithCount,
  ttlLabel,
} from "./approvals-format.ts";

const ID = "6f1c2a7e-1111-4222-8333-944455556666";

test("view and cursor are parsed defensively", () => {
  assert.deepEqual(parseApprovalsParams({}), { view: "pending", cursor: undefined });
  assert.deepEqual(parseApprovalsParams({ view: "history", cursor: "42" }), { view: "history", cursor: "42" });
  assert.deepEqual(parseApprovalsParams({ view: ["history", "x"] }), { view: "history", cursor: undefined });
  assert.deepEqual(parseApprovalsParams({ view: "all", cursor: "0" }), { view: "pending", cursor: undefined });
  assert.equal(parseApprovalsParams({ view: "rules" }).view, "rules");
  assert.equal(approvalsHref("rules"), "/app/approvals?view=rules");
  assert.equal(parseApprovalsParams({ cursor: "12; drop" }).cursor, undefined);
});

test("agent, tool and call filters are kept only when well formed", () => {
  const parsed = parseApprovalsParams({ agent_id: ID.toUpperCase(), tool: "reset_password", call: ID });
  assert.deepEqual(parsed, { view: "pending", cursor: undefined, agent_id: ID, tool: "reset_password", call: ID });
  assert.deepEqual(parseApprovalsParams({ agent_id: "x", tool: "Reset Password", call: "1" }), {
    view: "pending",
    cursor: undefined,
  });
});

test("each view asks the gateway for the right statuses", () => {
  assert.equal(approvalsQuery("pending"), "?status=pending&limit=25");
  assert.equal(approvalsQuery("history", "9"), "?status=decided&limit=25&cursor=9");
  assert.equal(
    approvalsQuery("pending", undefined, { tool: "reset_password", agent_id: ID }),
    `?status=pending&limit=25&agent_id=${ID}&tool=reset_password`,
  );
  assert.equal(approvalsHref("pending"), "/app/approvals");
  assert.equal(approvalsHref("history", "9"), "/app/approvals?view=history&cursor=9");
  assert.equal(approvalsHref("history", undefined, { tool: "lookup_user" }), "/app/approvals?view=history&tool=lookup_user");
});

test("filters survive a round trip through the URL", () => {
  for (const params of [
    { view: "history" as const, cursor: "77", tool: "reset_password", agent_id: ID },
    { view: "pending" as const, cursor: undefined, call: ID },
  ]) {
    const href = approvalsHref(params.view, params.cursor, params);
    const query = Object.fromEntries(new URL(href, "http://x").searchParams);
    assert.deepEqual(parseApprovalsParams(query), params);
  }
  assert.equal(auditTrailHref(ID), `/app/audit?call_id=${ID}`);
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

test("the countdown ticks in seconds near the end and minutes before", () => {
  const now = Date.parse("2026-12-21T10:00:00Z");
  const at = (ms: number) => new Date(now + ms).toISOString();
  assert.deepEqual(countdown(at(245_000), now), { label: "4:05 left", urgent: true, expired: false, nextTickMs: 1000 });
  assert.equal(countdown(at(245_400), now).nextTickMs, 400);
  assert.equal(countdown(at(9 * 60_000 + 59_000), now).label, "9:59 left");
  const fifty = countdown(at(52 * 60_000), now);
  assert.equal(fifty.label, "52 min left");
  assert.equal(fifty.urgent, false);
  assert.equal(countdown(at((3 * 60 + 10) * 60_000), now).label, "3 h 10 min left");
  assert.equal(countdown(at(2 * 3_600_000), now).label, "2 h left");
  assert.equal(countdown(at(5 * 86_400_000), now).label, "5 days left");
  assert.deepEqual(countdown(at(-1), now), { label: "Expired", urgent: true, expired: true, nextTickMs: 0 });
  assert.equal(countdown("garbage", now).expired, true);
});

test("the badge and the tab title carry the count", () => {
  assert.equal(badgeLabel(0), "");
  assert.equal(badgeLabel(null), "");
  assert.equal(badgeLabel(7), "7");
  assert.equal(badgeLabel(140), "99+");
  assert.equal(titleWithCount("Approvals · Conduit", 3), "(3) Approvals · Conduit");
  assert.equal(titleWithCount("(3) Approvals · Conduit", 4), "(4) Approvals · Conduit");
  assert.equal(titleWithCount("(99+) Approvals · Conduit", 0), "Approvals · Conduit");
});

test("the new-calls pill counts only arrivals", () => {
  const live = (n: number, newest: string | null) => ({
    pending_count: n,
    newest_call_id: newest,
    newest_requested_at: null,
    next_expires_at: null,
  });
  assert.equal(newSinceRender({ count: 3, newestId: "a" }, live(3, "a")), 0);
  assert.equal(newSinceRender({ count: 3, newestId: "a" }, live(2, "a")), 0, "a decision elsewhere is not new");
  assert.equal(newSinceRender({ count: 3, newestId: "a" }, live(5, "b")), 2);
  assert.equal(newSinceRender({ count: 3, newestId: "a" }, live(3, "b")), 1, "one decided, one arrived");
  assert.equal(newSinceRender({ count: 0, newestId: null }, live(1, "a")), 1);
  assert.equal(newSinceRender({ count: 2, newestId: "a" }, live(0, null)), 0);
});

test("args are shown exactly, indented", () => {
  assert.equal(prettyArgs({ email: "a@b.c", reason: "x" }), '{\n  "email": "a@b.c",\n  "reason": "x"\n}');
  assert.equal(prettyArgs(null), "{}");
});

test("the effect line says what approving does", () => {
  assert.equal(
    effectLine({ tool: "reset_password", args: { email: "dana@acme.example" } }),
    "Resets the password for dana@acme.example and signs that account out.",
  );
  assert.equal(effectLine({ tool: "reset_password", args: { email: 3 } }), "Resets a user's password.");
  assert.equal(effectLine({ tool: "create_ticket", args: {} }), "Runs create_ticket once with the arguments below.");
});

test("the decider reads as You for the signed-in person", () => {
  const call = { decided_by: "user_1", decided_by_name: "Priya Nair", decided_by_email: "p@acme.example" };
  assert.equal(deciderLabel(call, "user_1"), "You");
  assert.equal(deciderLabel(call, "user_2"), "Priya Nair");
  assert.equal(deciderLabel({ decided_by: "user_3", decided_by_name: null, decided_by_email: "e@x" }, null), "e@x");
  assert.equal(deciderLabel({ decided_by: "user_3" }, null), "user_3");
  assert.equal(deciderLabel({ decided_by: null }, "user_1"), null);
});

test("caller and trace links are shown only when safe", () => {
  assert.equal(callerLabel({ product: "tracebase", agent: "it-triage", version: "v3" }), "tracebase · it-triage · v3");
  assert.equal(callerLabel("tracebase"), null);
  assert.equal(callerProduct({ product: "tracebase" }), "Tracebase");
  assert.equal(callerProduct(null), null);
  assert.equal(safeHttpUrl("https://tb.example/runs/1"), "https://tb.example/runs/1");
  assert.equal(safeHttpUrl("javascript:alert(1)"), null);
  assert.equal(safeHttpUrl("not a url"), null);
});

test("the execution summary never claims a run that did not happen", () => {
  assert.equal(executionSummary({ status: "rejected", executed_at: null, error: null }), "Never ran: rejected.");
  assert.match(executionSummary({ status: "expired", executed_at: null, error: null }), /Never ran/);
  assert.match(executionSummary({ status: "withdrawn", executed_at: null, error: null }), /^Never ran: withdrawn by the agent/);
  assert.match(executionSummary({ status: "approved", executed_at: null, error: null }), /has not finished/);
  assert.match(executionSummary({ status: "execution_unknown", executed_at: null, error: null }), /^Outcome unknown.*target system/);
  assert.equal(executionSummary({ status: "approved", executed_at: "t", error: null }), "Ran once.");
  assert.match(executionSummary({ status: "approved", executed_at: "t", error: "NOT_FOUND" }), /NOT_FOUND/);
  assert.match(executionSummary({ status: "approved", executed_at: "t", error: "REVOKED" }), /^Never ran: .*REVOKED/);
  assert.match(executionSummary({ status: "approved", executed_at: "t", error: "UNAVAILABLE" }), /^Never ran/);
});

test("the toast after a decision tells the result", () => {
  assert.deepEqual(decisionToast({ tool: "reset_password", status: "approved", executed_at: "t", error: null }), {
    title: "Approved reset_password. It ran once.",
    tone: "success",
  });
  assert.equal(decisionToast({ tool: "x", status: "approved", executed_at: "t", error: "TIMEOUT" }).tone, "error");
  assert.equal(decisionToast({ tool: "x", status: "rejected", executed_at: null, error: null }).title, "Rejected x. It will not run.");
  assert.equal(decisionToast({ tool: "x", status: "execution_unknown", executed_at: null, error: null }).tone, "error");
});

test("shortcuts never fire while typing or with a modifier", () => {
  assert.equal(inboxKey({ key: "j" }), "next");
  assert.equal(inboxKey({ key: "k" }), "previous");
  assert.equal(inboxKey({ key: "a" }), "approve");
  assert.equal(inboxKey({ key: "r" }), "reject");
  assert.equal(inboxKey({ key: "x" }), "select");
  assert.equal(inboxKey({ key: "a", metaKey: true }), null);
  assert.equal(inboxKey({ key: "a", target: { tagName: "input" } }), null);
  assert.equal(inboxKey({ key: "r", target: { tagName: "DIV", isContentEditable: true } }), null);
  assert.equal(inboxKey({ key: "q" }), null);
});

test("policy hold times read plainly", () => {
  assert.equal(ttlLabel(null), "Default");
  assert.equal(ttlLabel(900), "15 min");
  assert.equal(ttlLabel(7200), "2 h");
  assert.equal(ttlLabel(86_400), "1 day");
  assert.equal(ttlLabel(259_200), "3 days");
});

test("Approve is explained, not refused, when another admin has to approve", () => {
  assert.match(selfApprovalNote({ status: "pending", self_approval_blocked: true }) ?? "", /another admin has to approve/);
  assert.equal(selfApprovalNote({ status: "pending", self_approval_blocked: false }), null);
  assert.equal(selfApprovalNote({ status: "pending" }), null);
  // Decided calls have no Approve button to explain.
  assert.equal(selfApprovalNote({ status: "approved", self_approval_blocked: true }), null);
});
