import { Suspense } from "react";

import { RetrievalPage } from "@/components/app/pages/RetrievalPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export default function Page() {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <RequireWorkspace next="/app/retrieval">{(user) => <RetrievalPage user={user} />}</RequireWorkspace>
    </Suspense>
  );
}
