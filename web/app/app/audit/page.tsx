import { Suspense } from "react";

import { AuditPage } from "@/components/app/pages/AuditPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export default function Page() {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <RequireWorkspace next="/app/audit">{(user) => <AuditPage user={user} />}</RequireWorkspace>
    </Suspense>
  );
}
