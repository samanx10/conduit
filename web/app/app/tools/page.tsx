import type { Metadata } from "next";
import { Suspense } from "react";

import { ToolsPage } from "@/components/app/pages/ToolsPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export const metadata: Metadata = { title: "Tools" };

export default function Page() {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <RequireWorkspace next="/app/tools">{(user) => <ToolsPage user={user} />}</RequireWorkspace>
    </Suspense>
  );
}
