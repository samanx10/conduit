"use server";

import { headers } from "next/headers";
import { revalidatePath } from "next/cache";
import { redirect } from "next/navigation";

import type { ActionState } from "@/lib/action-state";
import { auth } from "@/lib/auth";
import { requireUser } from "@/lib/session";
import { actorName } from "@/lib/workspace-changes";
import { getInvitation, recordAdminEventNow } from "@/lib/workspace-db";

/**
 * Accepting joins the workspace with the invited role and makes it the active
 * one. Better Auth checks that the signed-in person's confirmed email is the
 * invited address and that the invitation is still open.
 */
export async function acceptInvite(_prev: ActionState, form: FormData): Promise<ActionState> {
  const id = String(form.get("invitation") ?? "");
  const user = await requireUser(`/invite/${encodeURIComponent(id)}`);
  const invitation = await getInvitation(id);
  if (!invitation || invitation.status !== "pending" || invitation.expiresAt < new Date()) {
    return { error: "This invitation is no longer open. Ask for a new one." };
  }
  try {
    const result = await auth.api.acceptInvitation({ headers: await headers(), body: { invitationId: id } });
    await auth.api.setActiveOrganization({ headers: await headers(), body: { organizationId: invitation.organizationId } });
    await recordAdminEventNow({
      tenant: invitation.organizationId,
      actor: user.id,
      actorName: actorName(user),
      action: "member.join",
      targetType: "member",
      targetId: user.id,
      detail: { role: invitation.role, invitation: id, member: result?.member?.id ?? null },
    });
  } catch (err) {
    return { error: acceptError(err) };
  }
  revalidatePath("/", "layout");
  redirect("/app");
}

export async function declineInvite(_prev: ActionState, form: FormData): Promise<ActionState> {
  const id = String(form.get("invitation") ?? "");
  await requireUser(`/invite/${encodeURIComponent(id)}`);
  try {
    await auth.api.rejectInvitation({ headers: await headers(), body: { invitationId: id } });
  } catch (err) {
    return { error: acceptError(err) };
  }
  revalidatePath("/", "layout");
  redirect("/app");
}

function acceptError(err: unknown): string {
  const message = err instanceof Error ? err.message : "";
  if (/recipient/i.test(message)) return "This invitation was sent to a different email address.";
  if (/verif/i.test(message)) return "Confirm your email address first, then accept.";
  if (/limit/i.test(message)) return "This workspace is full (100 people).";
  return "Couldn't accept the invitation. Try again, or ask for a new one.";
}
