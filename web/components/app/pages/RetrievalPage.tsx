import { Search } from "lucide-react";

import { EmptyState, PageHeader } from "@/components/app/PageParts";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";

export function RetrievalPage({ user }: { user: WorkspaceUser }) {
  return (
    <>
      <PageHeader eyebrow={user.workspaceName} title="Retrieval" description="One query, ranked four ways: vector, keyword, fused and reranked, side by side." />
      <EmptyState icon={<Search />} title="Not built yet" description="The retrieval debugger lands with hybrid search. Today the gateway ranks by vector only." />
    </>
  );
}
