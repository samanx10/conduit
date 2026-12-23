// No `import "server-only"`: lib/auth.ts reads workspaceAccess() when it mints
// a token, and the Better Auth CLI loads that file outside Next. Relative
// imports only, so scripts/migrate-workspaces.ts and the node test runner
// can load it as is.
import { randomBytes } from "node:crypto";

import type { PoolClient } from "pg";

import { db } from "./db.ts";
import { type MembershipRow, pickMembership } from "./members.ts";
import { product } from "./product.ts";
import {
  type ClaimUser,
  isDemoUser,
  MAX_GROUPS,
  memberRole,
  NO_WORKSPACE,
  type WorkspaceAccess,
  type WorkspaceRole,
} from "./workspace-role.ts";

/**
 * Reads and writes on Better Auth's organization tables (organization,
 * member, invitation, team, teamMember) that the plugin's API doesn't offer
 * in one round trip, plus the admin log rows the web app writes for the
 * changes only it can make (members, invitations, groups, the name).
 *
 * Better Auth names tables after its models and keeps camelCase columns, so
 * those are double-quoted. Everything is parameterised.
 */

type Queryable = Pick<PoolClient, "query">;

export type Membership = MembershipRow & { memberId: string; role: Exclude<WorkspaceRole, "demo"> };

/** Every workspace the person belongs to, oldest membership first. */
export async function listMemberships(userId: string): Promise<Membership[]> {
  const { rows } = await db.query<{
    memberId: string;
    organizationId: string;
    organizationName: string;
    role: string;
    createdAt: Date;
  }>(
    `SELECT m.id AS "memberId", m."organizationId", o.name AS "organizationName", m.role, m."createdAt"
       FROM member m JOIN organization o ON o.id = m."organizationId"
      WHERE m."userId" = $1
      ORDER BY m."createdAt", m.id`,
    [userId],
  );
  return rows.map((r) => ({ ...r, role: memberRole(r.role) }));
}

/**
 * What the token and the UI act on: the active workspace (or the first one
 * joined), the role there, the person's group slugs there, and the number of
 * owners and admins. One query. Demo sign-ins get the shared demo workspace.
 */
export async function workspaceAccess(
  user: ClaimUser & { id: string },
  activeOrganizationId: string | null | undefined,
): Promise<WorkspaceAccess> {
  if (isDemoUser(user)) {
    return { tenant: user.workspaceId ?? product.demoWorkspace, role: "demo", groups: [], admins: null };
  }
  if (user.workspaceId) await migrateLegacyWorkspace(user.id);
  const { rows } = await db.query<{ organizationId: string; role: string; admins: string; groups: string[] }>(
    `SELECT m."organizationId", m.role,
            (SELECT count(*) FROM member a
              WHERE a."organizationId" = m."organizationId"
                AND (a.role LIKE '%owner%' OR a.role LIKE '%admin%')) AS admins,
            COALESCE((SELECT array_agg(t.slug ORDER BY t.slug)
                        FROM "teamMember" tm JOIN team t ON t.id = tm."teamId"
                       WHERE tm."userId" = m."userId" AND t."organizationId" = m."organizationId"), '{}') AS groups
       FROM member m
      WHERE m."userId" = $1
      ORDER BY (m."organizationId" = $2) DESC, m."createdAt", m.id
      LIMIT 1`,
    [user.id, activeOrganizationId ?? ""],
  );
  const row = rows[0];
  if (!row) return NO_WORKSPACE;
  return {
    tenant: row.organizationId,
    role: memberRole(row.role),
    groups: row.groups.slice(0, MAX_GROUPS),
    admins: Number(row.admins),
  };
}

/** The active membership with its workspace name, for the session (lib/session.ts). */
export async function activeMembership(userId: string, activeOrganizationId: string | null | undefined) {
  const memberships = await listMemberships(userId);
  return { active: pickMembership(memberships, activeOrganizationId), memberships };
}

/**
 * Turns a pre-organizations workspace (workspaceId on the user row) into an
 * organization with the same id, so the gateway's tenant and every row under
 * it stay as they are, and makes the user its owner. Idempotent: it clears
 * workspaceId in the same transaction, so it runs once per user, and a
 * workspace that was deleted since is never brought back. Used lazily on the
 * next sign-in and by `pnpm workspaces:migrate` for everyone at once.
 */
export async function migrateLegacyWorkspace(userId: string): Promise<"migrated" | "skipped"> {
  const client = await db.connect();
  try {
    await client.query("BEGIN");
    const { rows } = await client.query<{ workspaceId: string | null; workspaceName: string | null; isAnonymous: boolean | null; role: string | null }>(
      `SELECT "workspaceId", "workspaceName", "isAnonymous", role FROM "user" WHERE id = $1 FOR UPDATE`,
      [userId],
    );
    const user = rows[0];
    if (!user?.workspaceId || isDemoUser(user)) {
      await client.query("ROLLBACK");
      return "skipped";
    }
    const id = user.workspaceId;
    await client.query(
      `INSERT INTO organization (id, name, slug, "createdAt") VALUES ($1, $2, $1, now()) ON CONFLICT (id) DO NOTHING`,
      [id, user.workspaceName?.trim() || `My ${product.workspaceNoun}`],
    );
    // One owner per workspace: if someone already owns it, join as an admin.
    const { rows: owners } = await client.query(
      `SELECT 1 FROM member WHERE "organizationId" = $1 AND role LIKE '%owner%' LIMIT 1`,
      [id],
    );
    const { rowCount } = await client.query(`SELECT 1 FROM member WHERE "organizationId" = $1 AND "userId" = $2`, [id, userId]);
    if (!rowCount) {
      await client.query(
        `INSERT INTO member (id, "organizationId", "userId", role, "createdAt") VALUES ($1, $2, $3, $4, now())`,
        [newRowId(), id, userId, owners.length ? "admin" : "owner"],
      );
    }
    await client.query(`UPDATE "user" SET "workspaceId" = NULL, "updatedAt" = now() WHERE id = $1`, [userId]);
    await client.query("COMMIT");
    return "migrated";
  } catch (err) {
    await client.query("ROLLBACK").catch(() => {});
    throw err;
  } finally {
    client.release();
  }
}

/** Every user still on a pre-organizations workspace (the migration script). */
export async function legacyWorkspaceUsers(): Promise<string[]> {
  const { rows } = await db.query<{ id: string }>(
    `SELECT id FROM "user" WHERE "workspaceId" IS NOT NULL AND COALESCE("isAnonymous", false) = false AND COALESCE(role, '') <> 'demo' ORDER BY "createdAt"`,
  );
  return rows.map((r) => r.id);
}

// --- People and groups, for Settings -----------------------------------------

export type MemberRow = {
  memberId: string;
  userId: string;
  role: Exclude<WorkspaceRole, "demo">;
  joinedAt: Date;
  name: string;
  email: string;
  image: string | null;
};

export async function listMembers(organizationId: string): Promise<MemberRow[]> {
  const { rows } = await db.query<Omit<MemberRow, "role"> & { role: string }>(
    `SELECT m.id AS "memberId", m."userId", m.role, m."createdAt" AS "joinedAt", u.name, u.email, u.image
       FROM member m JOIN "user" u ON u.id = m."userId"
      WHERE m."organizationId" = $1
      ORDER BY m."createdAt", m.id`,
    [organizationId],
  );
  const rank = { owner: 0, admin: 1, member: 2 } as const;
  return rows
    .map((r) => ({ ...r, role: memberRole(r.role) }))
    .sort((a, b) => rank[a.role] - rank[b.role] || a.joinedAt.getTime() - b.joinedAt.getTime());
}

export async function findMember(organizationId: string, memberId: string): Promise<MemberRow | null> {
  const members = await listMembers(organizationId);
  return members.find((m) => m.memberId === memberId) ?? null;
}

export type InvitationRow = {
  id: string;
  email: string;
  role: Exclude<WorkspaceRole, "demo">;
  expiresAt: Date;
  createdAt: Date;
  inviterName: string | null;
};

/** Open invitations: pending and not yet expired, newest first. */
export async function listInvitations(organizationId: string): Promise<InvitationRow[]> {
  const { rows } = await db.query<Omit<InvitationRow, "role"> & { role: string }>(
    `SELECT i.id, i.email, i.role, i."expiresAt", i."createdAt", COALESCE(NULLIF(u.name, ''), u.email) AS "inviterName"
       FROM invitation i LEFT JOIN "user" u ON u.id = i."inviterId"
      WHERE i."organizationId" = $1 AND i.status = 'pending' AND i."expiresAt" > now()
      ORDER BY i."createdAt" DESC`,
    [organizationId],
  );
  return rows.map((r) => ({ ...r, role: memberRole(r.role) }));
}

export type PendingInvite = { id: string; organizationName: string; role: Exclude<WorkspaceRole, "demo">; inviterName: string | null };

/**
 * Open invitations addressed to a confirmed email, for the person to accept.
 * An unconfirmed address proves nothing, so it sees none.
 */
export async function pendingInvitesFor(email: string | null, emailVerified: boolean): Promise<PendingInvite[]> {
  if (!email || !emailVerified) return [];
  const { rows } = await db.query<Omit<PendingInvite, "role"> & { role: string }>(
    `SELECT i.id, o.name AS "organizationName", i.role, COALESCE(NULLIF(u.name, ''), u.email) AS "inviterName"
       FROM invitation i
       JOIN organization o ON o.id = i."organizationId"
       LEFT JOIN "user" u ON u.id = i."inviterId"
      WHERE lower(i.email) = lower($1) AND i.status = 'pending' AND i."expiresAt" > now()
        AND NOT EXISTS (SELECT 1 FROM member m JOIN "user" me ON me.id = m."userId"
                         WHERE m."organizationId" = i."organizationId" AND lower(me.email) = lower($1))
      ORDER BY i."createdAt" DESC`,
    [email],
  );
  return rows.map((r) => ({ ...r, role: memberRole(r.role) }));
}

export type InvitationDetail = {
  id: string;
  organizationId: string;
  organizationName: string;
  email: string;
  role: Exclude<WorkspaceRole, "demo">;
  status: string;
  expiresAt: Date;
  inviterName: string | null;
};

/** One invitation, for its landing page. The page shows it only to its recipient. */
export async function getInvitation(id: string): Promise<InvitationDetail | null> {
  const { rows } = await db.query<Omit<InvitationDetail, "role"> & { role: string }>(
    `SELECT i.id, i."organizationId", o.name AS "organizationName", i.email, i.role, i.status, i."expiresAt",
            COALESCE(NULLIF(u.name, ''), u.email) AS "inviterName"
       FROM invitation i
       JOIN organization o ON o.id = i."organizationId"
       LEFT JOIN "user" u ON u.id = i."inviterId"
      WHERE i.id = $1`,
    [id],
  );
  const row = rows[0];
  return row ? { ...row, role: memberRole(row.role) } : null;
}

export type GroupRow = { id: string; name: string; slug: string; memberIds: string[] };

/** Groups (Better Auth teams) with the user ids in each, by name. */
export async function listGroups(organizationId: string): Promise<GroupRow[]> {
  const { rows } = await db.query<GroupRow>(
    `SELECT t.id, t.name, t.slug,
            COALESCE(array_agg(tm."userId" ORDER BY tm."createdAt") FILTER (WHERE tm."userId" IS NOT NULL), '{}') AS "memberIds"
       FROM team t LEFT JOIN "teamMember" tm ON tm."teamId" = t.id
      WHERE t."organizationId" = $1
      GROUP BY t.id
      ORDER BY lower(t.name)`,
    [organizationId],
  );
  return rows;
}

/**
 * Hands the workspace to another member in one transaction: they become the
 * owner and the current owner an admin, so there is never zero or two owners.
 */
export async function transferOwnership(
  organizationId: string,
  fromUserId: string,
  toMemberId: string,
  event: Omit<AdminEvent, "tenant" | "action" | "targetType" | "targetId">,
): Promise<"ok" | "not_owner" | "no_member"> {
  const client = await db.connect();
  try {
    await client.query("BEGIN");
    const { rows } = await client.query<{ id: string; userId: string; role: string }>(
      `SELECT id, "userId", role FROM member WHERE "organizationId" = $1 FOR UPDATE`,
      [organizationId],
    );
    const from = rows.find((m) => m.userId === fromUserId);
    const to = rows.find((m) => m.id === toMemberId);
    if (!from || memberRole(from.role) !== "owner") {
      await client.query("ROLLBACK");
      return "not_owner";
    }
    if (!to || to.id === from.id) {
      await client.query("ROLLBACK");
      return "no_member";
    }
    await client.query(`UPDATE member SET role = 'owner' WHERE id = $1`, [to.id]);
    await client.query(`UPDATE member SET role = 'admin' WHERE id = $1`, [from.id]);
    await recordAdminEvent(client, {
      ...event,
      tenant: organizationId,
      action: "workspace.transfer",
      targetType: "member",
      targetId: to.userId,
      detail: { ...event.detail, from_user: fromUserId, previous_role: memberRole(to.role) },
    });
    await client.query("COMMIT");
    return "ok";
  } catch (err) {
    await client.query("ROLLBACK").catch(() => {});
    throw err;
  } finally {
    client.release();
  }
}

// --- Admin log ----------------------------------------------------------------

/** Actions the web app writes (contract K2 plus groups and transfer). */
export type WebAdminAction =
  | "member.invite"
  | "member.uninvite"
  | "member.join"
  | "member.role"
  | "member.remove"
  | "member.leave"
  | "group.create"
  | "group.delete"
  | "group.member_add"
  | "group.member_remove"
  | "workspace.create"
  | "workspace.rename"
  | "workspace.transfer"
  | "workspace.delete";

export type AdminEvent = {
  tenant: string;
  actor: string;
  actorName: string;
  action: WebAdminAction;
  targetType: "member" | "group" | "workspace";
  targetId: string;
  detail?: Record<string, unknown>;
};

/**
 * One admin_events row (migration 00110: the web login may only insert). Pass
 * the transaction's client when the change is a SQL write here; Better Auth's
 * own writes commit first, so their row follows right after.
 */
export async function recordAdminEvent(client: Queryable, event: AdminEvent): Promise<void> {
  const detail = JSON.stringify(event.detail ?? {});
  if (detail.length > 8 << 10) throw new Error("admin event detail over 8 KiB");
  await client.query(
    `INSERT INTO admin_events (tenant_id, actor, actor_name, action, target_type, target_id, detail)
     VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb)`,
    [event.tenant, event.actor, event.actorName.slice(0, 200), event.action, event.targetType, event.targetId, detail],
  );
}

export function recordAdminEventNow(event: AdminEvent): Promise<void> {
  return recordAdminEvent(db, event);
}

function newRowId(): string {
  return randomBytes(16).toString("hex");
}
