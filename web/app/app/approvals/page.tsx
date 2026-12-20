import { Suspense } from "react";

import { ApprovalsPage } from "@/components/app/pages/ApprovalsPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export default function Page() {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <RequireWorkspace next="/app/approvals">{(user) => <ApprovalsPage user={user} />}</RequireWorkspace>
    </Suspense>
  );
}
