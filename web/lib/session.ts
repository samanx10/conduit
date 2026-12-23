import "server-only";

import { headers } from "next/headers";
import { redirect } from "next/navigation";
import { cache } from "react";

import { auth } from "@/lib/auth";
import { product } from "@/lib/product";
import { activeMembership, type Membership, migrateLegacyWorkspace } from "@/lib/workspace-db";
import { isDemoUser, type Workspace, type WorkspaceRole } from "@/lib/workspace-role";

/**
 * Data access layer for the session. Every protected page and server action goes
 * through here; the proxy's cookie check is only an optimistic early redirect.
 */

export type CurrentUser = {
  id: string;
  name: string;
  email: string | null;
  emailVerified: boolean;
  image: string | null;
  role: "user" | "demo" | "admin";
  /** The role the gateway sees in this user's token, in the active workspace. */
  workspaceRole: WorkspaceRole;
  isDemo: boolean;
  /** The active workspace (a Better Auth organization id, the gateway's tenant). */
  workspaceId: string | null;
  workspaceName: string | null;
  /** This person's membership in the active workspace (null for demo and before onboarding). */
  memberId: string | null;
  /** Every workspace the person belongs to, for the switcher. */
  memberships: Membership[];
};

/** One session lookup per request, however many components ask. */
export const getCurrentUser = cache(async (): Promise<CurrentUser | null> => {
  const session = await auth.api.getSession({ headers: await headers() });
  if (!session) return null;

  const { user } = session;
  const isDemo = isDemoUser(user);
  const base = {
    id: user.id,
    name: user.name,
    // Demo users carry a placeholder email; never show it.
    email: isDemo ? null : user.email,
    emailVerified: Boolean(user.emailVerified),
    image: user.image ?? null,
    role: toRole(user.role),
    isDemo,
  };
  if (isDemo) {
    return {
      ...base,
      workspaceRole: "demo",
      workspaceId: user.workspaceId ?? product.demoWorkspace,
      workspaceName: "Demo workspace",
      memberId: null,
      memberships: [],
    };
  }
  // A workspace from before organizations becomes one on first sight.
  if (user.workspaceId) await migrateLegacyWorkspace(user.id);
  const { active, memberships } = await activeMembership(user.id, session.session.activeOrganizationId);
  return {
    ...base,
    workspaceRole: active?.role ?? "member",
    workspaceId: active?.organizationId ?? null,
    workspaceName: active?.organizationName ?? null,
    memberId: active?.memberId ?? null,
    memberships,
  };
});

/** The narrow, client-safe view of the session that useWorkspace() returns. */
export async function getWorkspace(): Promise<Workspace | null> {
  const user = await getCurrentUser();
  if (!user) return null;
  return {
    id: user.workspaceId,
    name: user.workspaceName,
    role: user.workspaceRole,
    isDemo: user.isDemo,
    user: { id: user.id, name: user.isDemo ? "Demo session" : user.name, email: user.email },
  };
}

/** Redirects to /login (preserving where the user was going) when signed out. */
export async function requireUser(next: string): Promise<CurrentUser> {
  const user = await getCurrentUser();
  if (!user) {
    redirect(`/login?next=${encodeURIComponent(next)}`);
  }
  return user;
}

function toRole(value: unknown): CurrentUser["role"] {
  return value === "demo" || value === "admin" ? value : "user";
}
