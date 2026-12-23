import assert from "node:assert/strict";
import { randomBytes } from "node:crypto";
import { after, test } from "node:test";

/**
 * Against a real Postgres with Better Auth's tables (pnpm auth:migrate):
 * WORKSPACE_TEST_DATABASE_URL, e.g. the dev database as its owner. Skipped
 * without it, like the gateway's integration tests without DATABASE_URL.
 */
const url = process.env.WORKSPACE_TEST_DATABASE_URL;
if (url) process.env.DATABASE_URL = url;
const skip = url ? false : "WORKSPACE_TEST_DATABASE_URL not set";

const mod = url ? await import("./workspace-db.ts") : null;
const { db } = url ? await import("./db.ts") : { db: null };

const tag = randomBytes(4).toString("hex");
const ids: string[] = [];
const orgs: string[] = [];

async function user(name: string, extra: Record<string, unknown> = {}): Promise<string> {
  const id = `u_${tag}_${name}`;
  ids.push(id);
  await db!.query(
    `INSERT INTO "user" (id, name, email, "emailVerified", "createdAt", "updatedAt", "isAnonymous", role, "workspaceId", "workspaceName")
     VALUES ($1, $2, $3, true, now(), now(), $4, $5, $6, $7)`,
    [id, name, `${name}.${tag}@example.com`, extra.isAnonymous ?? false, extra.role ?? "user", extra.workspaceId ?? null, extra.workspaceName ?? null],
  );
  return id;
}

after(async () => {
  if (!db) return;
  await db.query(`DELETE FROM organization WHERE id = ANY($1)`, [orgs]);
  await db.query(`DELETE FROM "user" WHERE id = ANY($1)`, [ids]);
  await db.end();
});

test("a pre-organizations workspace becomes an organization with the same id, once", { skip }, async () => {
  const ws = `wor_${tag}aa`;
  orgs.push(ws);
  const ann = await user("ann", { workspaceId: ws, workspaceName: "Ann's team" });
  assert.equal(await mod!.migrateLegacyWorkspace(ann), "migrated");
  assert.equal(await mod!.migrateLegacyWorkspace(ann), "skipped");

  const memberships = await mod!.listMemberships(ann);
  assert.equal(memberships.length, 1);
  assert.equal(memberships[0].organizationId, ws);
  assert.equal(memberships[0].organizationName, "Ann's team");
  assert.equal(memberships[0].role, "owner");
  const { rows } = await db!.query(`SELECT "workspaceId" FROM "user" WHERE id = $1`, [ann]);
  assert.equal(rows[0].workspaceId, null);
});

test("demo sign-ins are never migrated and get the demo tenant", { skip }, async () => {
  const demo = await user("demo", { isAnonymous: true, role: "demo", workspaceId: "acme" });
  assert.equal(await mod!.migrateLegacyWorkspace(demo), "skipped");
  const access = await mod!.workspaceAccess({ id: demo, isAnonymous: true, role: "demo", workspaceId: "acme" }, null);
  assert.deepEqual(access, { tenant: "acme", role: "demo", groups: [], admins: null });
});

test("access follows the active workspace: role, team slugs and the admin count", { skip }, async () => {
  const a = `wor_${tag}bb`;
  const b = `wor_${tag}cc`;
  orgs.push(a, b);
  const bo = await user("bo");
  const cy = await user("cy");
  for (const [org, name] of [[a, "A"], [b, "B"]]) {
    await db!.query(`INSERT INTO organization (id, name, slug, "createdAt") VALUES ($1, $2, $1, now())`, [org, name]);
  }
  await db!.query(
    `INSERT INTO member (id, "organizationId", "userId", role, "createdAt") VALUES
       ($1, $3, $5, 'owner', now() - interval '2 days'),
       ($2, $3, $6, 'admin', now()),
       ($7, $4, $5, 'member', now() - interval '1 day')`,
    [`m1${tag}`, `m2${tag}`, a, b, bo, cy, `m3${tag}`],
  );
  await db!.query(`INSERT INTO team (id, name, slug, "memberCount", "organizationId", "createdAt") VALUES ($1, 'HR', 'hr', 1, $2, now()), ($3, 'IT', 'it', 1, $4, now())`, [`t1${tag}`, a, `t2${tag}`, b]);
  await db!.query(`INSERT INTO "teamMember" (id, "teamId", "userId", "createdAt") VALUES ($1, $2, $3, now()), ($4, $5, $3, now())`, [`tm1${tag}`, `t1${tag}`, bo, `tm2${tag}`, `t2${tag}`]);

  // No active workspace: the first joined (A, where Bo is owner).
  assert.deepEqual(await mod!.workspaceAccess({ id: bo }, null), { tenant: a, role: "owner", groups: ["hr"], admins: 2 });
  // Active B: a member there, with B's groups only (B has no owner or admin).
  assert.deepEqual(await mod!.workspaceAccess({ id: bo }, b), { tenant: b, role: "member", groups: ["it"], admins: 0 });
  // An active id the person no longer belongs to falls back.
  assert.equal((await mod!.workspaceAccess({ id: cy }, b)).tenant, a);
  // No memberships at all.
  const none = await user("none");
  assert.equal((await mod!.workspaceAccess({ id: none }, null)).tenant, null);
});

test("ownership moves in one step and is logged", { skip }, async () => {
  const org = `wor_${tag}dd`;
  orgs.push(org);
  const own = await user("own");
  const next = await user("next");
  await db!.query(`INSERT INTO organization (id, name, slug, "createdAt") VALUES ($1, 'D', $1, now())`, [org]);
  await db!.query(`INSERT INTO member (id, "organizationId", "userId", role, "createdAt") VALUES ($1, $3, $4, 'owner', now()), ($2, $3, $5, 'member', now())`, [`m4${tag}`, `m5${tag}`, org, own, next]);
  assert.equal(await mod!.transferOwnership(org, next, `m4${tag}`, { actor: next, actorName: "x" }), "not_owner");
  assert.equal(await mod!.transferOwnership(org, own, `m5${tag}`, { actor: own, actorName: "Own" }), "ok");
  const roles = Object.fromEntries((await mod!.listMembers(org)).map((m) => [m.userId, m.role]));
  assert.deepEqual(roles, { [own]: "admin", [next]: "owner" });
  const { rows } = await db!.query(`SELECT action, target_id FROM admin_events WHERE tenant_id = $1`, [org]);
  assert.deepEqual(rows, [{ action: "workspace.transfer", target_id: next }]);
});

test("invitations: open ones for a confirmed address only", { skip }, async () => {
  const org = `wor_${tag}ee`;
  orgs.push(org);
  const inviter = await user("inviter");
  await db!.query(`INSERT INTO organization (id, name, slug, "createdAt") VALUES ($1, 'E', $1, now())`, [org]);
  await db!.query(
    `INSERT INTO invitation (id, "organizationId", email, role, status, "expiresAt", "createdAt", "inviterId") VALUES
       ($1, $3, $4, 'admin', 'pending', now() + interval '1 day', now(), $5),
       ($2, $3, $4, 'member', 'pending', now() - interval '1 day', now(), $5)`,
    [`i1${tag}`, `i2${tag}`, org, `Zed.${tag}@Example.com`, inviter],
  );
  const open = await mod!.pendingInvitesFor(`zed.${tag}@example.com`, true);
  assert.deepEqual(open.map((i) => [i.id, i.role, i.organizationName]), [[`i1${tag}`, "admin", "E"]]);
  assert.deepEqual(await mod!.pendingInvitesFor(`zed.${tag}@example.com`, false), []);
  assert.equal((await mod!.getInvitation(`i1${tag}`))?.organizationId, org);
});
