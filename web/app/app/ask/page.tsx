import type { Metadata } from "next";
import { Suspense } from "react";

import { AskPage } from "@/components/app/pages/AskPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export const metadata: Metadata = { title: "Ask" };

export default function Page({ searchParams }: PageProps<"/app/ask">) {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <RequireWorkspace next="/app/ask">{(user) => <AskPage user={user} searchParams={searchParams} />}</RequireWorkspace>
    </Suspense>
  );
}
