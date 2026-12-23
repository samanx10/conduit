import type { Metadata } from "next";
import { type ReactNode, Suspense } from "react";

import { AppShell } from "@/components/app/AppShell";
import { WorkspaceProvider } from "@/components/app/WorkspaceProvider";
import { PageSkeleton } from "@/components/app/WorkspaceGate";
import { getWorkspace } from "@/lib/session";

export const metadata: Metadata = {
  title: { template: "%s | Conduit", default: "Conduit" },
  robots: { index: false },
};

/**
 * Protected shell. The frame (sidebar, header, account menu) is product-owned:
 * components/app/AppShell. Each page also checks the session itself (lib/session.ts).
 * Client components read the workspace and role with useWorkspace().
 */
export default function AppLayout({ children }: LayoutProps<"/app">) {
  return (
    <AppShell>
      <Suspense fallback={<PageSkeleton />}>
        <WorkspaceScope>{children}</WorkspaceScope>
      </Suspense>
    </AppShell>
  );
}

/**
 * Starts the session read inside the boundary and passes the promise down
 * without awaiting it, so pages stream as before and each useWorkspace()
 * caller waits only for itself.
 */
function WorkspaceScope({ children }: { children: ReactNode }) {
  return <WorkspaceProvider workspace={getWorkspace()}>{children}</WorkspaceProvider>;
}
