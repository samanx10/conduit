import { Suspense } from "react";

import { AskPage } from "@/components/app/pages/AskPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export default function Page() {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <RequireWorkspace next="/app/ask">{(user) => <AskPage user={user} />}</RequireWorkspace>
    </Suspense>
  );
}
