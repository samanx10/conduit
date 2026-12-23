import type { Metadata } from "next";
import { Suspense } from "react";

import { GrantsPage } from "@/components/app/pages/GrantsPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export const metadata: Metadata = { title: "Grants" };

export default function Page() {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <RequireWorkspace next="/app/grants">{(user) => <GrantsPage user={user} />}</RequireWorkspace>
    </Suspense>
  );
}
