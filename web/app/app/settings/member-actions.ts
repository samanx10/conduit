"use server";

import { headers } from "next/headers";
import { redirect } from "next/navigation";
import { revalidatePath } from "next/cache";

import type { ActionState } from "@/lib/action-state";
import { auth } from "@/lib/auth";
import {
  parseAssignableRole,
  parseGroupName,
  parseInvite,
  removalRefusal,
  roleChangeRefusal,
  transferRefusal,
} from "@/lib/members";
import { type CurrentUser, requireUser } from "@/lib/session";
import { actorName } from "@/lib/workspace-changes";
import { type AdminEvent, findMember, listGroups, listInvitations, recordAdminEventNow, transferOwnership } from "@/lib/workspace-db";
import { roleAtLeast, type WorkspaceRole } from "@/lib/workspace-role";

/**
 * People and groups in Settings (Phase 8 W1 item 3). Each action re-reads the
 * session, checks the rule in lib/members.ts, makes the change through
 * Better Auth's server API (which checks its own permissions too) and then
 * records it in the admin log. The organization endpoints are closed to the
 * browser (lib/auth.ts), so these are the only way in.
 */

const SETTINGS = "/app/settings";

type Workspace = CurrentUser & { workspaceId: string; memberId: string };

async function requireRole(min: WorkspaceRole): Promise<Workspace | string> {
  const user = await requireUser(SETTINGS);
  if (user.isDemo) return "The demo workspace is read-only.";
  if (!user.workspaceId || !user.memberId) return "Finish setting up your workspace first.";
  if (!roleAtLeast(user.workspaceRole, min)) {
    return min === "owner" ? "Only the workspace owner can do this." : "Only admins can manage people and groups.";
  }
  return user as Workspace;
}

function event(user: Workspace, e: Omit<AdminEvent, "tenant" | "actor" | "actorName">): AdminEvent {
  return { ...e, tenant: user.workspaceId, actor: user.id, actorName: actorName(user) };
}

/** Better Auth's error messages are for developers; these are for people. */
function problem(err: unknown, fallback: string): string {
  const message = err instanceof Error ? err.message : "";
  if (/already a member/i.test(message)) return "That person is already in this workspace.";
  if (/already invited/i.test(message)) return "That address already has an open invitation.";
  if (/limit/i.test(message)) return "This workspace is full (100 people).";
  if (/not allowed|forbidden/i.test(message)) return "You don't have permission to do that.";
  return fallback;
}

export async function inviteMember(_prev: ActionState, form: FormData): Promise<ActionState> {
  const user = await requireRole("admin");
  if (typeof user === "string") return { error: user };
  const parsed = parseInvite(form.get("email"), form.get("role"));
  if (!parsed.ok) return { error: parsed.error };
  try {
    const invitation = await auth.api.createInvitation({
      headers: await headers(),
      body: { email: parsed.value.email, role: parsed.value.role, organizationId: user.workspaceId, resend: true },
    });
    await recordAdminEventNow(
      event(user, {
        action: "member.invite",
        targetType: "member",
        targetId: parsed.value.email,
        detail: { email: parsed.value.email, role: parsed.value.role, invitation: invitation?.id ?? null },
      }),
    );
  } catch (err) {
    return { error: problem(err, "Couldn't send the invitation. Try again.") };
  }
  revalidatePath(SETTINGS);
  return { error: null };
}

export async function resendInvitation(_prev: ActionState, form: FormData): Promise<ActionState> {
  const user = await requireRole("admin");
  if (typeof user === "string") return { error: user };
  const invitation = (await listInvitations(user.workspaceId)).find((i) => i.id === form.get("invitation"));
  if (!invitation) return { error: "That invitation is no longer open." };
  try {
    await auth.api.createInvitation({
      headers: await headers(),
      body: { email: invitation.email, role: invitation.role === "admin" ? "admin" : "member", organizationId: user.workspaceId, resend: true },
    });
  } catch (err) {
    return { error: problem(err, "Couldn't resend the invitation.") };
  }
  revalidatePath(SETTINGS);
  return { error: null };
}

export async function cancelInvitation(_prev: ActionState, form: FormData): Promise<ActionState> {
  const user = await requireRole("admin");
  if (typeof user === "string") return { error: user };
  const invitation = (await listInvitations(user.workspaceId)).find((i) => i.id === form.get("invitation"));
  if (!invitation) return { error: "That invitation is no longer open." };
  try {
    await auth.api.cancelInvitation({ headers: await headers(), body: { invitationId: invitation.id } });
    await recordAdminEventNow(
      event(user, { action: "member.uninvite", targetType: "member", targetId: invitation.email, detail: { email: invitation.email } }),
    );
  } catch (err) {
    return { error: problem(err, "Couldn't withdraw the invitation.") };
  }
  revalidatePath(SETTINGS);
  return { error: null };
}

export async function changeMemberRole(_prev: ActionState, form: FormData): Promise<ActionState> {
  const user = await requireRole("admin");
  if (typeof user === "string") return { error: user };
  const target = await findMember(user.workspaceId, String(form.get("member") ?? ""));
  if (!target) return { error: "That person is no longer in this workspace." };
  const to = String(form.get("role") ?? "");
  const refusal = roleChangeRefusal({ userId: user.id, role: user.workspaceRole }, target, to);
  if (refusal) return { error: refusal };
  const role = parseAssignableRole(to);
  if (!role.ok || role.value === target.role) return { error: null };
  try {
    await auth.api.updateMemberRole({
      headers: await headers(),
      body: { memberId: target.memberId, role: role.value, organizationId: user.workspaceId },
    });
    await recordAdminEventNow(
      event(user, {
        action: "member.role",
        targetType: "member",
        targetId: target.userId,
        detail: { email: target.email, from: target.role, to: role.value },
      }),
    );
  } catch (err) {
    return { error: problem(err, "Couldn't change the role.") };
  }
  revalidatePath(SETTINGS);
  return { error: null };
}

export async function removeMember(_prev: ActionState, form: FormData): Promise<ActionState> {
  const user = await requireRole("member");
  if (typeof user === "string") return { error: user };
  const target = await findMember(user.workspaceId, String(form.get("member") ?? ""));
  if (!target) return { error: "That person is no longer in this workspace." };
  const refusal = removalRefusal({ userId: user.id, role: user.workspaceRole }, target);
  if (refusal) return { error: refusal };
  const leaving = target.userId === user.id;
  try {
    // Better Auth also takes the person out of the workspace's groups, so
    // rejoining later starts with none.
    if (leaving) {
      await auth.api.leaveOrganization({ headers: await headers(), body: { organizationId: user.workspaceId } });
    } else {
      await auth.api.removeMember({
        headers: await headers(),
        body: { memberIdOrEmail: target.memberId, organizationId: user.workspaceId },
      });
    }
    await recordAdminEventNow(
      event(user, {
        action: leaving ? "member.leave" : "member.remove",
        targetType: "member",
        targetId: target.userId,
        detail: { email: target.email, role: target.role },
      }),
    );
  } catch (err) {
    return { error: problem(err, leaving ? "Couldn't leave the workspace." : "Couldn't remove them.") };
  }
  if (leaving) {
    revalidatePath("/", "layout");
    redirect("/app");
  }
  revalidatePath(SETTINGS);
  return { error: null };
}

export async function transferWorkspace(_prev: ActionState, form: FormData): Promise<ActionState> {
  const user = await requireRole("owner");
  if (typeof user === "string") return { error: user };
  const target = await findMember(user.workspaceId, String(form.get("member") ?? ""));
  if (!target) return { error: "That person is no longer in this workspace." };
  const refusal = transferRefusal({ userId: user.id, role: user.workspaceRole }, target);
  if (refusal) return { error: refusal };
  if (String(form.get("confirm") ?? "").trim().toLowerCase() !== target.email.toLowerCase()) {
    return { error: `Type ${target.email} to confirm.` };
  }
  const result = await transferOwnership(user.workspaceId, user.id, target.memberId, {
    actor: user.id,
    actorName: actorName(user),
    detail: { email: target.email },
  });
  if (result === "not_owner") return { error: "Only the workspace owner can do this." };
  if (result === "no_member") return { error: "That person is no longer in this workspace." };
  revalidatePath(SETTINGS);
  return { error: null };
}

// --- Groups ---------------------------------------------------------------

export async function createGroup(_prev: ActionState, form: FormData): Promise<ActionState> {
  const user = await requireRole("admin");
  if (typeof user === "string") return { error: user };
  const groups = await listGroups(user.workspaceId);
  const parsed = parseGroupName(form.get("name"), groups.map((g) => g.slug));
  if (!parsed.ok) return { error: parsed.error };
  if (groups.length >= 100) return { error: "A workspace can have at most 100 groups." };
  try {
    const team = await auth.api.createTeam({
      headers: await headers(),
      body: { name: parsed.value.name, slug: parsed.value.slug, organizationId: user.workspaceId },
    });
    await recordAdminEventNow(
      event(user, { action: "group.create", targetType: "group", targetId: team.id, detail: parsed.value }),
    );
  } catch (err) {
    return { error: problem(err, "Couldn't create the group.") };
  }
  revalidatePath(SETTINGS);
  return { error: null };
}

export async function deleteGroup(_prev: ActionState, form: FormData): Promise<ActionState> {
  const user = await requireRole("admin");
  if (typeof user === "string") return { error: user };
  const group = (await listGroups(user.workspaceId)).find((g) => g.id === form.get("group"));
  if (!group) return { error: "That group no longer exists." };
  try {
    await auth.api.removeTeam({ headers: await headers(), body: { teamId: group.id, organizationId: user.workspaceId } });
    await recordAdminEventNow(
      event(user, { action: "group.delete", targetType: "group", targetId: group.id, detail: { name: group.name, slug: group.slug } }),
    );
  } catch (err) {
    return { error: problem(err, "Couldn't delete the group.") };
  }
  revalidatePath(SETTINGS);
  return { error: null };
}

export async function addToGroup(_prev: ActionState, form: FormData): Promise<ActionState> {
  return changeGroupMember(form, true);
}

export async function removeFromGroup(_prev: ActionState, form: FormData): Promise<ActionState> {
  return changeGroupMember(form, false);
}

async function changeGroupMember(form: FormData, add: boolean): Promise<ActionState> {
  const user = await requireRole("admin");
  if (typeof user === "string") return { error: user };
  const group = (await listGroups(user.workspaceId)).find((g) => g.id === form.get("group"));
  if (!group) return { error: "That group no longer exists." };
  const target = await findMember(user.workspaceId, String(form.get("member") ?? ""));
  if (!target) return { error: add ? "Pick someone to add." : "That person is no longer in this workspace." };
  if (add === group.memberIds.includes(target.userId)) return { error: null };
  try {
    const body = { teamId: group.id, userId: target.userId, organizationId: user.workspaceId };
    if (add) await auth.api.addTeamMember({ headers: await headers(), body });
    else await auth.api.removeTeamMember({ headers: await headers(), body });
    await recordAdminEventNow(
      event(user, {
        action: add ? "group.member_add" : "group.member_remove",
        targetType: "group",
        targetId: group.id,
        detail: { slug: group.slug, user: target.userId, email: target.email },
      }),
    );
  } catch (err) {
    return { error: problem(err, add ? "Couldn't add them to the group." : "Couldn't remove them from the group.") };
  }
  revalidatePath(SETTINGS);
  return { error: null };
}
