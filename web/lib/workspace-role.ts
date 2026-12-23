/**
 * Workspace roles and the gateway's human JWT claims (Phase 8 contract K1).
 *
 * Pure and isomorphic: lib/auth.ts mints the claims with it, server pages and
 * client components gate controls with it, and the gateway applies the same
 * order (gateway/internal/auth/principal.go). The gateway is the authority;
 * gating here only keeps people from pressing buttons that will be refused.
 */

/** Least to most privileged. A route or control names the least role it needs. */
export const WORKSPACE_ROLES = ["demo", "member", "admin", "owner"] as const;
export type WorkspaceRole = (typeof WORKSPACE_ROLES)[number];

/** Most groups a token carries (K1); the gateway drops any beyond this. */
export const MAX_GROUPS = 20;
const MAX_CLAIM_LENGTH = 200;

/** Reads a stored or claimed role. Anything unknown, including the pre-roles "user", is a member. */
export function toWorkspaceRole(value: unknown): WorkspaceRole {
  return typeof value === "string" && (WORKSPACE_ROLES as readonly string[]).includes(value)
    ? (value as WorkspaceRole)
    : "member";
}

/** True when `have` may do what `min` may. */
export function roleAtLeast(have: WorkspaceRole, min: WorkspaceRole): boolean {
  return WORKSPACE_ROLES.indexOf(have) >= WORKSPACE_ROLES.indexOf(min);
}

/** The fields of a Better Auth user row that the claims read. */
export type ClaimUser = {
  name?: string | null;
  email?: string | null;
  role?: string | null;
  isAnonymous?: boolean | null;
  workspaceId?: string | null;
};

/** True for the shared, read-only demo sign-in. */
export function isDemoUser(user: ClaimUser): boolean {
  return Boolean(user.isAnonymous) || user.role === "demo";
}

/**
 * Reads a Better Auth organization role (member.role). The plugin stores a
 * comma-separated list; the strongest known role wins, anything else is a
 * member. Never demo: demo is a sign-in, not a membership.
 */
export function memberRole(value: unknown): Exclude<WorkspaceRole, "demo"> {
  const roles = typeof value === "string" ? value.split(",").map((r) => r.trim()) : [];
  if (roles.includes("owner")) return "owner";
  if (roles.includes("admin")) return "admin";
  return "member";
}

/**
 * What the signed-in person holds in their active workspace (W1 item 2):
 * the workspace id (the gateway's tenant), their role, their groups (team
 * slugs) and how many owners and admins the workspace has (the gateway's
 * self-approval guard reads it). A person with no workspace yet has tenant
 * null; the demo sign-in has the demo tenant and role demo.
 */
export type WorkspaceAccess = {
  tenant: string | null;
  role: WorkspaceRole;
  groups: readonly string[];
  /** Owners plus admins in the workspace; null when unknown (demo, no workspace). */
  admins: number | null;
};

export const NO_WORKSPACE: WorkspaceAccess = { tenant: null, role: "member", groups: [], admins: null };

export type ApiClaims = {
  role: WorkspaceRole;
  groups: string[];
  name: string | null;
  email: string | null;
  admins: number | null;
} & Record<string, string | string[] | number | null>;

/**
 * The payload of the JWT the gateway verifies (K1): role, groups (team slugs,
 * at most 20), name and email for audit rows, the admin count for the
 * self-approval guard, and the tenant under `workspaceClaim`. `sub` is added
 * by the JWT plugin.
 */
export function apiClaims(user: ClaimUser, workspaceClaim: string, access: WorkspaceAccess): ApiClaims {
  const demo = isDemoUser(user) || access.role === "demo";
  return {
    role: demo ? "demo" : access.role,
    groups: demo ? [] : normalizeGroups(access.groups),
    name: clip(user.name),
    // Demo users carry a placeholder address; it names nobody.
    email: demo ? null : clip(user.email),
    admins: demo ? null : access.admins,
    [workspaceClaim]: access.tenant,
  };
}

/** Non-empty, unique, at most MAX_GROUPS, in the order given. */
export function normalizeGroups(groups: readonly string[]): string[] {
  return [...new Set(groups.filter((g) => g.length > 0 && g.length <= MAX_CLAIM_LENGTH))].slice(0, MAX_GROUPS);
}

function clip(value: string | null | undefined): string | null {
  const v = value?.trim();
  return v ? v.slice(0, MAX_CLAIM_LENGTH) : null;
}

/** What the signed-in person's workspace looks like to the UI (useWorkspace). */
export type Workspace = {
  id: string | null;
  name: string | null;
  role: WorkspaceRole;
  isDemo: boolean;
  user: { id: string; name: string; email: string | null };
};

export type LockReason = { kind: "demo" | "role"; message: string };

/**
 * Why a control needing `min` is locked for `workspace`, or null when it is
 * not. The copy is shown next to the disabled control (DemoLock).
 */
export function lockReason(workspace: Pick<Workspace, "role" | "isDemo"> | null, min: WorkspaceRole): LockReason | null {
  if (!workspace) return { kind: "role", message: "Sign in to make changes." };
  if (workspace.isDemo || workspace.role === "demo") {
    return min === "demo" ? null : { kind: "demo", message: "Read-only demo." };
  }
  if (roleAtLeast(workspace.role, min)) return null;
  return {
    kind: "role",
    message: min === "owner" ? "Only the workspace owner can do this." : `Needs the ${min} role. Ask a workspace admin.`,
  };
}
