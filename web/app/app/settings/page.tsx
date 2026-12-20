import { Suspense } from "react";

import { SettingsPage } from "@/components/app/pages/SettingsPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export default function Page() {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <RequireWorkspace next="/app/settings">{(user) => <SettingsPage user={user} />}</RequireWorkspace>
    </Suspense>
  );
}
