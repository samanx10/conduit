import { Suspense } from "react";

import { ApprovalsPage } from "@/components/app/pages/ApprovalsPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export default function Page({ searchParams }: PageProps<"/app/approvals">) {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <RequireWorkspace next="/app/approvals">{(user) => <ApprovalsPage user={user} searchParams={searchParams} />}</RequireWorkspace>
    </Suspense>
  );
}
