import { Suspense } from "react";

import { GrantsPage } from "@/components/app/pages/GrantsPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export default function Page() {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <RequireWorkspace next="/app/grants">{(user) => <GrantsPage user={user} />}</RequireWorkspace>
    </Suspense>
  );
}
