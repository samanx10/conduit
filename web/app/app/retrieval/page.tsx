import type { Metadata } from "next";
import { Suspense } from "react";

import { RetrievalPage } from "@/components/app/pages/RetrievalPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export const metadata: Metadata = { title: "Retrieval" };

export default function Page({ searchParams }: PageProps<"/app/retrieval">) {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <RequireWorkspace next="/app/retrieval">
        {(user) => <RetrievalPage user={user} searchParams={searchParams} />}
      </RequireWorkspace>
    </Suspense>
  );
}
