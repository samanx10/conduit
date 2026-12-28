import type { Metadata } from "next";
import { Suspense } from "react";

import { SettingsPage } from "@/components/app/pages/SettingsPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export const metadata: Metadata = { title: "Settings" };

export default function Page({ searchParams }: PageProps<"/app/settings">) {
  return (
    <Suspense fallback={<PageSkeleton />}>
      {searchParams.then(({ slack }) => (
        <RequireWorkspace next="/app/settings">
          {(user) => <SettingsPage user={user} slackStatus={typeof slack === "string" ? slack : undefined} />}
        </RequireWorkspace>
      ))}
    </Suspense>
  );
}
