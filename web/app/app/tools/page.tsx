import type { Metadata } from "next";
import { Suspense } from "react";

import { ToolsPage } from "@/components/app/pages/ToolsPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export const metadata: Metadata = { title: "Tools" };

export default function Page({ searchParams }: PageProps<"/app/tools">) {
  return (
    <Suspense fallback={<PageSkeleton />}>
      {searchParams.then(({ oauth }) => (
        <RequireWorkspace next="/app/tools">
          {(user) => <ToolsPage user={user} oauthStatus={typeof oauth === "string" ? oauth : undefined} />}
        </RequireWorkspace>
      ))}
    </Suspense>
  );
}
