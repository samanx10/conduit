import type { Metadata } from "next";
import { Suspense } from "react";

import { AuditPage } from "@/components/app/pages/AuditPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export const metadata: Metadata = { title: "Audit" };

export default function Page({ searchParams }: PageProps<"/app/audit">) {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <RequireWorkspace next="/app/audit">{(user) => <AuditPage user={user} searchParams={searchParams} />}</RequireWorkspace>
    </Suspense>
  );
}
