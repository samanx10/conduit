import type { Metadata } from "next";
import { Suspense } from "react";

import { DocumentDetailPage } from "@/components/app/pages/DocumentDetailPage";
import { PageSkeleton, RequireWorkspace } from "@/components/app/WorkspaceGate";

export const metadata: Metadata = { title: "Document" };

export default function Page({ params }: PageProps<"/app/documents/[id]">) {
  return (
    <Suspense fallback={<PageSkeleton />}>
      <Detail params={params} />
    </Suspense>
  );
}

async function Detail({ params }: Pick<PageProps<"/app/documents/[id]">, "params">) {
  const { id } = await params;
  return (
    <RequireWorkspace next={`/app/documents/${encodeURIComponent(id)}`}>
      {(user) => <DocumentDetailPage user={user} id={id} />}
    </RequireWorkspace>
  );
}
