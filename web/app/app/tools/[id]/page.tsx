import type { Metadata } from "next";
import { Suspense } from "react";

import { ToolServerPage } from "@/components/app/pages/ToolServerPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export const metadata: Metadata = { title: "MCP server" };

export default function Page({ params }: PageProps<"/app/tools/[id]">) {
  return (
    <Suspense fallback={<PageSkeleton />}>
      {params.then(({ id }) => (
        <RequireWorkspace next={`/app/tools/${encodeURIComponent(id)}`}>
          {(user) => <ToolServerPage user={user} id={id} />}
        </RequireWorkspace>
      ))}
    </Suspense>
  );
}
