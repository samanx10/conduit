import { Suspense } from "react";

import { DocumentsPage } from "@/components/app/pages/DocumentsPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export default function Page() {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <RequireWorkspace next="/app/documents">{(user) => <DocumentsPage user={user} />}</RequireWorkspace>
    </Suspense>
  );
}
