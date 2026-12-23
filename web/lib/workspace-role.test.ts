import assert from "node:assert/strict";
import { test } from "node:test";

import {
  apiClaims,
  isDemoUser,
  lockReason,
  MAX_GROUPS,
  memberRole,
  NO_WORKSPACE,
  normalizeGroups,
  roleAtLeast,
  toWorkspaceRole,
  WORKSPACE_ROLES,
} from "./workspace-role.ts";

test("roles are ordered demo < member < admin < owner", () => {
  WORKSPACE_ROLES.forEach((have, i) => {
    WORKSPACE_ROLES.forEach((need, j) => {
      assert.equal(roleAtLeast(have, need), i >= j, `${have} vs ${need}`);
    });
  });
});

test("unknown and pre-roles values read as member", () => {
  assert.equal(toWorkspaceRole("admin"), "admin");
  assert.equal(toWorkspaceRole("user"), "member");
  assert.equal(toWorkspaceRole(undefined), "member");
  assert.equal(toWorkspaceRole("root"), "member");
});

test("organization roles read as their strongest known role, never demo", () => {
  assert.equal(memberRole("owner"), "owner");
  assert.equal(memberRole("member,admin"), "admin");
  assert.equal(memberRole("admin, owner"), "owner");
  assert.equal(memberRole("demo"), "member");
  assert.equal(memberRole(undefined), "member");
  assert.equal(isDemoUser({ isAnonymous: true }), true);
  assert.equal(isDemoUser({ role: "demo" }), true);
  assert.equal(isDemoUser({ role: "user" }), false);
});

const ann = { name: " Ann ", email: "ann@example.com", role: "user" };

test("claims carry the active membership: role, groups, admins and the tenant", () => {
  assert.deepEqual(apiClaims(ann, "tenant", { tenant: "wor_1", role: "admin", groups: ["hr"], admins: 2 }), {
    role: "admin",
    groups: ["hr"],
    name: "Ann",
    email: "ann@example.com",
    admins: 2,
    tenant: "wor_1",
  });
  // Before onboarding there is no tenant yet; the claim is null, not absent.
  const none = apiClaims({ name: "Bo", email: "bo@example.com" }, "tenant", NO_WORKSPACE);
  assert.equal(none.tenant, null);
  assert.equal(none.role, "member");
  assert.equal(none.admins, null);
});

test("demo claims name no one and carry no groups, whatever the access says", () => {
  const claims = apiClaims({ name: "Demo user", email: "x@demo.invalid", isAnonymous: true }, "tenant", {
    tenant: "acme",
    role: "owner",
    groups: ["hr"],
    admins: 3,
  });
  assert.equal(claims.role, "demo");
  assert.equal(claims.email, null);
  assert.deepEqual(claims.groups, []);
  assert.equal(claims.admins, null);
  assert.equal(claims.tenant, "acme");
});

test("groups are deduplicated and capped", () => {
  const many = Array.from({ length: 30 }, (_, i) => `team-${i}`);
  const claims = apiClaims({}, "tenant", { tenant: "w", role: "member", groups: ["hr", "hr", "", ...many], admins: 1 });
  assert.equal(claims.groups.length, MAX_GROUPS);
  assert.deepEqual(claims.groups.slice(0, 2), ["hr", "team-0"]);
  assert.deepEqual(normalizeGroups(["a", "a", "b"]), ["a", "b"]);
});

test("lock copy explains what is missing", () => {
  assert.equal(lockReason({ role: "admin", isDemo: false }, "admin"), null);
  assert.equal(lockReason({ role: "demo", isDemo: true }, "demo"), null);
  assert.equal(lockReason({ role: "demo", isDemo: true }, "member")?.kind, "demo");
  assert.equal(lockReason({ role: "member", isDemo: false }, "admin")?.message, "Needs the admin role. Ask a workspace admin.");
  assert.equal(lockReason({ role: "admin", isDemo: false }, "owner")?.message, "Only the workspace owner can do this.");
  assert.equal(lockReason(null, "member")?.kind, "role");
});
