import type { Metadata } from "next";
import { Suspense } from "react";

import { DocumentsPage } from "@/components/app/pages/DocumentsPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export const metadata: Metadata = { title: "Documents" };

export default function Page({ searchParams }: PageProps<"/app/documents">) {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <RequireWorkspace next="/app/documents">
        {(user) => <DocumentsPage user={user} searchParams={searchParams} />}
      </RequireWorkspace>
    </Suspense>
  );
}
