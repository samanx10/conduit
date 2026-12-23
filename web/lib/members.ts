/**
 * Who may do what to whom among a workspace's people (Phase 8 W1 items 2-3,
 * assumption A2-A3), plus the small parsers the member and group forms share.
 *
 * Pure and isomorphic: the settings actions enforce these rules on the server
 * (Better Auth checks its own permissions too), and the settings sections use
 * the same functions to decide which controls to show.
 */

import { memberRole, roleAtLeast, type WorkspaceRole } from "./workspace-role.ts";

/** Roles an invite or a role change may hand out. Owner moves only by transfer. */
export const ASSIGNABLE_ROLES = ["member", "admin"] as const;
export type AssignableRole = (typeof ASSIGNABLE_ROLES)[number];

export const ROLE_LABELS: Record<WorkspaceRole, string> = {
  owner: "Owner",
  admin: "Admin",
  member: "Member",
  demo: "Demo",
};

/** What each role may do, in a line, for the role picker and the members list. */
export const ROLE_HINTS: Record<AssignableRole | "owner", string> = {
  member: "Reads everything, uploads documents, asks and searches.",
  admin: "Also manages agents, grants, the model key, people and groups, and approves held calls.",
  owner: "Also deletes the workspace and hands ownership on. One per workspace.",
};

export const MAX_GROUP_NAME = 40;
export const MAX_WORKSPACE_NAME = 60;
const MAX_EMAIL = 254;
// Deliberately loose: one @, something on both sides, a dot in the domain.
// The invitation email is the real proof that the address works.
const EMAIL = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;

export type Parsed<T> = { ok: true; value: T } | { ok: false; error: string };

export function parseInvite(email: unknown, role: unknown): Parsed<{ email: string; role: AssignableRole }> {
  const address = typeof email === "string" ? email.trim().toLowerCase() : "";
  if (!address) return { ok: false, error: "Enter an email address." };
  if (address.length > MAX_EMAIL || !EMAIL.test(address)) return { ok: false, error: "That doesn't look like an email address." };
  const parsed = parseAssignableRole(role);
  if (!parsed.ok) return parsed;
  return { ok: true, value: { email: address, role: parsed.value } };
}

export function parseAssignableRole(role: unknown): Parsed<AssignableRole> {
  if (typeof role === "string" && (ASSIGNABLE_ROLES as readonly string[]).includes(role)) {
    return { ok: true, value: role as AssignableRole };
  }
  return { ok: false, error: "Pick Member or Admin." };
}

/** Collapses whitespace; refuses empty and over-long names. */
export function parseWorkspaceName(name: unknown): Parsed<string> {
  const value = typeof name === "string" ? name.trim().replace(/\s+/g, " ") : "";
  if (!value) return { ok: false, error: "Give the workspace a name." };
  if (value.length > MAX_WORKSPACE_NAME) return { ok: false, error: `Keep it under ${MAX_WORKSPACE_NAME} characters.` };
  return { ok: true, value };
}

/**
 * A group's slug: what documents' "Visible to" lists and the token's `groups`
 * claim carry. Lowercase letters, digits and single hyphens, at most 40
 * characters. It is fixed when the group is made, so renaming a group can
 * never change who sees a document.
 */
export function groupSlug(name: string): string {
  return name
    .normalize("NFKD")
    .replace(/[\u0300-\u036f]/g, "")
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, MAX_GROUP_NAME)
    .replace(/-+$/g, "");
}

export function parseGroupName(name: unknown, taken: readonly string[]): Parsed<{ name: string; slug: string }> {
  const value = typeof name === "string" ? name.trim().replace(/\s+/g, " ") : "";
  if (!value) return { ok: false, error: "Give the group a name." };
  if (value.length > MAX_GROUP_NAME) return { ok: false, error: `Keep it under ${MAX_GROUP_NAME} characters.` };
  const slug = groupSlug(value);
  if (!slug) return { ok: false, error: "Use at least one letter or digit." };
  if (taken.includes(slug)) return { ok: false, error: `A group called "${slug}" already exists.` };
  return { ok: true, value: { name: value, slug } };
}

/** A workspace id in the format onboarding has always used: wor_ and 16 hex digits. */
export function newWorkspaceId(randomHex: (bytes: number) => string): string {
  return `wor_${randomHex(8)}`;
}

export type MembershipRow = {
  organizationId: string;
  organizationName: string;
  role: string;
  createdAt: Date | string;
};

/**
 * The workspace a session acts in: the session's active one when the person
 * still belongs to it, else the one they joined first. Null with no
 * memberships at all.
 */
export function pickMembership<T extends MembershipRow>(memberships: readonly T[], activeId: string | null | undefined): T | null {
  if (memberships.length === 0) return null;
  const active = activeId ? memberships.find((m) => m.organizationId === activeId) : undefined;
  if (active) return active;
  return [...memberships].sort((a, b) => new Date(a.createdAt).getTime() - new Date(b.createdAt).getTime())[0];
}

export type Person = { userId: string; role: string };

/**
 * Why `actor` can't change `target`'s role to `to`, or null when they can.
 * Admins manage members and other admins; nobody changes their own role or
 * the owner's (ownership moves only by transfer); owner is never handed out
 * this way.
 */
export function roleChangeRefusal(actor: Person, target: Person, to: string): string | null {
  const actorRole = memberRole(actor.role);
  if (!roleAtLeast(actorRole, "admin")) return "Only admins can change roles.";
  if (!parseAssignableRole(to).ok) return "Pick Member or Admin. Ownership moves with Transfer ownership.";
  if (actor.userId === target.userId) return "You can't change your own role. Ask another admin.";
  if (memberRole(target.role) === "owner") return "The owner's role changes only when they transfer ownership.";
  return null;
}

/** Why `actor` can't remove `target`, or null. Leaving (target = actor) is allowed for everyone but the owner. */
export function removalRefusal(actor: Person, target: Person): string | null {
  const targetRole = memberRole(target.role);
  if (targetRole === "owner") {
    return actor.userId === target.userId
      ? "Transfer ownership before you leave."
      : "The owner can't be removed. They can transfer ownership first.";
  }
  if (actor.userId === target.userId) return null;
  if (!roleAtLeast(memberRole(actor.role), "admin")) return "Only admins can remove people.";
  return null;
}

/** Why `actor` can't hand the workspace to `target`, or null. */
export function transferRefusal(actor: Person, target: Person): string | null {
  if (memberRole(actor.role) !== "owner") return "Only the owner can transfer ownership.";
  if (actor.userId === target.userId) return "You already own this workspace.";
  return null;
}

/** "in 3 days", "in 5 hours", "expired": for pending invitations. */
export function expiresIn(expiresAt: Date | string, now: Date = new Date()): string {
  const ms = new Date(expiresAt).getTime() - now.getTime();
  if (ms <= 0) return "expired";
  const hours = Math.round(ms / 3_600_000);
  if (hours < 1) return "in under an hour";
  if (hours < 48) return `in ${hours} hour${hours === 1 ? "" : "s"}`;
  return `in ${Math.round(hours / 24)} days`;
}
