"use server";

import { revalidatePath } from "next/cache";
import { redirect } from "next/navigation";

import { parseWorkspaceName } from "@/lib/members";
import { product } from "@/lib/product";
import { requireUser } from "@/lib/session";
import { createWorkspace, renameWorkspace } from "@/lib/workspace-changes";
import { roleAtLeast } from "@/lib/workspace-role";

export type NameFormState = { error: string | null; value: string };

/**
 * Onboarding's name step. With no workspace yet it creates one: a Better Auth
 * organization this person owns, which the session then points at. With a
 * workspace, an admin or the owner renames it.
 */
export async function nameWorkspace(_prev: NameFormState, formData: FormData): Promise<NameFormState> {
  const user = await requireUser("/onboarding");
  const raw = String(formData.get("name") ?? "");
  const parsed = parseWorkspaceName(raw);
  if (!parsed.ok) return { error: parsed.error, value: raw };
  if (user.isDemo) redirect("/app");

  if (user.workspaceId) {
    if (!roleAtLeast(user.workspaceRole, "admin")) {
      return { error: `Only an admin can rename this ${product.workspaceNoun}.`, value: parsed.value };
    }
    await renameWorkspace(user, user.workspaceId, user.workspaceName, parsed.value);
    revalidatePath("/", "layout");
    redirect("/app");
  }
  await createWorkspace(user, parsed.value);
  redirect("/onboarding?step=sample");
}

export async function skipOnboarding() {
  const user = await requireUser("/onboarding");
  if (!user.workspaceId && !user.isDemo) await createWorkspace(user, `My ${product.workspaceNoun}`);
  revalidatePath("/", "layout");
  redirect("/app");
}
