"use client";

import { createContext, type ReactNode, use } from "react";

import { roleAtLeast, type Workspace, type WorkspaceRole } from "@/lib/workspace-role";

const WorkspaceContext = createContext<Promise<Workspace | null> | null>(null);

/**
 * Hands the signed-in person's workspace (id, name, role, demo flag) to every
 * client component under /app. app/app/layout.tsx creates the promise once per
 * request, inside a Suspense boundary, and does not await it, so the shell
 * renders without waiting for the session.
 */
export function WorkspaceProvider({ workspace, children }: { workspace: Promise<Workspace | null>; children: ReactNode }) {
  return <WorkspaceContext value={workspace}>{children}</WorkspaceContext>;
}

/**
 * The current workspace, or null when signed out. It suspends until the
 * session is read, so call it below a <Suspense> boundary (every /app page
 * body already is one).
 */
export function useWorkspace(): Workspace | null {
  const workspace = use(WorkspaceContext);
  if (!workspace) throw new Error("useWorkspace must be used inside the /app layout (WorkspaceProvider)");
  return use(workspace);
}

/** True when the signed-in person holds at least `min` (and is not the demo, unless min is demo). */
export function useCan(min: WorkspaceRole): boolean {
  const workspace = useWorkspace();
  return workspace !== null && roleAtLeast(workspace.role, min);
}
