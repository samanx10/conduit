import type { Metadata } from "next";
import { Suspense } from "react";

import { AgentsPage } from "@/components/app/pages/AgentsPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export const metadata: Metadata = { title: "Agents" };

export default function Page() {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <RequireWorkspace next="/app/agents">{(user) => <AgentsPage user={user} />}</RequireWorkspace>
    </Suspense>
  );
}
