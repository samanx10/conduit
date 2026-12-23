import assert from "node:assert/strict";
import { test } from "node:test";

import {
  expiresIn,
  groupSlug,
  newWorkspaceId,
  parseGroupName,
  parseInvite,
  parseWorkspaceName,
  pickMembership,
  removalRefusal,
  roleChangeRefusal,
  transferRefusal,
} from "./members.ts";

test("invites take a real-looking address and member or admin only", () => {
  assert.deepEqual(parseInvite("  Priya@Example.com ", "admin"), { ok: true, value: { email: "priya@example.com", role: "admin" } });
  assert.equal(parseInvite("", "member").ok, false);
  assert.equal(parseInvite("priya", "member").ok, false);
  assert.equal(parseInvite("a@b", "member").ok, false);
  assert.equal(parseInvite("priya@example.com", "owner").ok, false);
  assert.equal(parseInvite("priya@example.com", undefined).ok, false);
  assert.equal(parseInvite(`${"a".repeat(250)}@example.com`, "member").ok, false);
});

test("workspace names are trimmed, collapsed and capped", () => {
  assert.deepEqual(parseWorkspaceName("  Acme   support "), { ok: true, value: "Acme support" });
  assert.equal(parseWorkspaceName("   ").ok, false);
  assert.equal(parseWorkspaceName("x".repeat(61)).ok, false);
});

test("group slugs are stable, url-safe and unique per workspace", () => {
  assert.equal(groupSlug("HR"), "hr");
  assert.equal(groupSlug("  Sales & Ops / EMEA "), "sales-ops-emea");
  assert.equal(groupSlug("Ünïcode Team"), "unicode-team");
  assert.equal(groupSlug("!!!"), "");
  assert.ok(groupSlug("a ".repeat(40)).length <= 40);
  assert.ok(!groupSlug("a ".repeat(40)).endsWith("-"));
  assert.deepEqual(parseGroupName("Finance", ["hr"]), { ok: true, value: { name: "Finance", slug: "finance" } });
  assert.equal(parseGroupName("HR", ["hr"]).ok, false);
  assert.equal(parseGroupName("***", []).ok, false);
  assert.equal(parseGroupName("", []).ok, false);
});

test("workspace ids keep the wor_ + 16 hex format", () => {
  assert.equal(newWorkspaceId((n) => "ab".repeat(n)), `wor_${"ab".repeat(8)}`);
});

test("the active workspace wins while you still belong to it, else the first joined", () => {
  const rows = [
    { organizationId: "b", organizationName: "B", role: "member", createdAt: "2026-02-01" },
    { organizationId: "a", organizationName: "A", role: "owner", createdAt: "2026-01-01" },
  ];
  assert.equal(pickMembership(rows, "b")?.organizationId, "b");
  assert.equal(pickMembership(rows, "gone")?.organizationId, "a");
  assert.equal(pickMembership(rows, null)?.organizationId, "a");
  assert.equal(pickMembership([], "a"), null);
});

const owner = { userId: "o", role: "owner" };
const admin = { userId: "a", role: "admin" };
const admin2 = { userId: "a2", role: "admin" };
const member = { userId: "m", role: "member" };

test("role changes: admins manage others, never themselves or the owner, never to owner", () => {
  assert.equal(roleChangeRefusal(admin, member, "admin"), null);
  assert.equal(roleChangeRefusal(admin, admin2, "member"), null);
  assert.equal(roleChangeRefusal(owner, admin, "member"), null);
  assert.match(roleChangeRefusal(member, admin, "member") ?? "", /Only admins/);
  assert.match(roleChangeRefusal(admin, admin, "member") ?? "", /your own role/);
  assert.match(roleChangeRefusal(admin, owner, "member") ?? "", /transfer/);
  assert.match(roleChangeRefusal(owner, member, "owner") ?? "", /Transfer ownership/);
});

test("removal: admins remove others, anyone but the owner may leave", () => {
  assert.equal(removalRefusal(admin, member), null);
  assert.equal(removalRefusal(admin, admin2), null);
  assert.equal(removalRefusal(member, member), null);
  assert.match(removalRefusal(member, admin) ?? "", /Only admins/);
  assert.match(removalRefusal(admin, owner) ?? "", /owner can't be removed/);
  assert.match(removalRefusal(owner, owner) ?? "", /Transfer ownership/);
});

test("only the owner transfers, and not to themselves", () => {
  assert.equal(transferRefusal(owner, member), null);
  assert.match(transferRefusal(admin, member) ?? "", /Only the owner/);
  assert.match(transferRefusal(owner, owner) ?? "", /already own/);
});

test("invitation expiry reads in plain words", () => {
  const now = new Date("2026-12-23T00:00:00Z");
  assert.equal(expiresIn("2026-12-22T00:00:00Z", now), "expired");
  assert.equal(expiresIn("2026-12-23T00:20:00Z", now), "in under an hour");
  assert.equal(expiresIn("2026-12-23T05:00:00Z", now), "in 5 hours");
  assert.equal(expiresIn("2026-12-30T00:00:00Z", now), "in 7 days");
});
