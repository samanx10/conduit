import { redirect } from "next/navigation";
import type { ReactNode } from "react";

import { Skeleton } from "@/components/ui/skeleton";
import { type CurrentUser, requireUser } from "@/lib/session";
import { pendingInvitesFor } from "@/lib/workspace-db";

export type WorkspaceUser = CurrentUser & { workspaceId: string; workspaceName: string | null };

/**
 * Every /app page body renders inside this: signed out goes to /login; no
 * workspace yet goes to the newest open invitation for the person's confirmed
 * email, else to onboarding. Session reads are runtime data, so callers wrap
 * it in Suspense (cacheComponents is on).
 */
export async function RequireWorkspace({
  next,
  children,
}: {
  next: string;
  children: (user: WorkspaceUser) => ReactNode;
}) {
  const user = await requireUser(next);
  if (!user.workspaceId) {
    const [invite] = await pendingInvitesFor(user.email, user.emailVerified);
    redirect(invite ? `/invite/${encodeURIComponent(invite.id)}` : "/onboarding");
  }
  return children({ ...user, workspaceId: user.workspaceId });
}

export function PageSkeleton() {
  return (
    <div aria-hidden="true" className="flex flex-col gap-8">
      <Skeleton className="h-10 w-56" />
      <Skeleton className="h-48 w-full" />
    </div>
  );
}
