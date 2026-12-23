"use server";

import { headers } from "next/headers";
import { revalidatePath } from "next/cache";
import { redirect } from "next/navigation";

import type { ActionState } from "@/lib/action-state";
import { auth } from "@/lib/auth";
import { parseWorkspaceName } from "@/lib/members";
import { requireUser } from "@/lib/session";
import { createWorkspace, switchWorkspace } from "@/lib/workspace-changes";

export async function signOut() {
  try {
    await auth.api.signOut({ headers: await headers() });
  } catch {
    // Already signed out or session expired: the cookie is cleared either way.
  }
  redirect("/");
}

/** The sidebar's workspace switcher: act in another workspace this person belongs to. */
export async function switchTo(_prev: ActionState, form: FormData): Promise<ActionState> {
  const user = await requireUser("/app");
  const id = String(form.get("workspace") ?? "");
  if (!user.memberships.some((m) => m.organizationId === id)) {
    return { error: "You're not a member of that workspace." };
  }
  if (id !== user.workspaceId) await switchWorkspace(id);
  revalidatePath("/", "layout");
  redirect("/app");
}

/** "New workspace" in the switcher: you own it, and it becomes the active one. */
export async function newWorkspace(_prev: ActionState, form: FormData): Promise<ActionState> {
  const user = await requireUser("/app");
  if (user.isDemo) return { error: "The demo sign-in can't create workspaces. Create a free account first." };
  const parsed = parseWorkspaceName(form.get("name"));
  if (!parsed.ok) return { error: parsed.error };
  if (user.memberships.length >= 20) return { error: "You can belong to at most 20 workspaces." };
  await createWorkspace(user, parsed.value);
  revalidatePath("/", "layout");
  redirect("/app");
}
