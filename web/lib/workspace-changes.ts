import "server-only";

import { headers } from "next/headers";

import { auth } from "@/lib/auth";
import type { CurrentUser } from "@/lib/session";
import { recordAdminEventNow } from "@/lib/workspace-db";

/**
 * Workspace changes the web app makes itself (Better Auth owns the tables), each
 * followed by its admin log row. Callers validate input and check the role
 * first; these only do the change.
 */

type Actor = Pick<CurrentUser, "id" | "name" | "email">;

export function actorName(user: Actor): string {
  return user.name || user.email || "";
}

/**
 * Creates a workspace owned by the signed-in person and makes it the active
 * one (lib/auth.ts gives it its wor_ id).
 */
export async function createWorkspace(user: Actor, name: string): Promise<string> {
  const org = await auth.api.createOrganization({
    headers: await headers(),
    // lib/auth.ts replaces the slug with the id; Better Auth requires one.
    body: { name, slug: `new-${user.id}-${Date.now()}` },
  });
  await recordAdminEventNow({
    tenant: org.id,
    actor: user.id,
    actorName: actorName(user),
    action: "workspace.create",
    targetType: "workspace",
    targetId: org.id,
    detail: { name },
  });
  return org.id;
}

export async function renameWorkspace(user: Actor, workspaceId: string, from: string | null, to: string): Promise<void> {
  if (to === from) return;
  await auth.api.updateOrganization({
    headers: await headers(),
    body: { organizationId: workspaceId, data: { name: to } },
  });
  await recordAdminEventNow({
    tenant: workspaceId,
    actor: user.id,
    actorName: actorName(user),
    action: "workspace.rename",
    targetType: "workspace",
    targetId: workspaceId,
    detail: { from, to },
  });
}

/** Points the session at another workspace the person belongs to. */
export async function switchWorkspace(workspaceId: string): Promise<void> {
  await auth.api.setActiveOrganization({ headers: await headers(), body: { organizationId: workspaceId } });
}
