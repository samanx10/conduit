import type { Metadata } from "next";
import { Suspense } from "react";

import { OverviewPage } from "@/components/app/pages/OverviewPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export const metadata: Metadata = { title: "Overview" };

/** Kit route for /app. The body is product-specific: components/app/pages/OverviewPage. */
export default function AppHome() {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <RequireWorkspace next="/app">{(user) => <OverviewPage user={user} />}</RequireWorkspace>
    </Suspense>
  );
}
