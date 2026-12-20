import { RetrievalDebugger } from "@/components/app/knowledge/RetrievalDebugger";
import { PageHeader } from "@/components/app/PageParts";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";

export function RetrievalPage({ user }: { user: WorkspaceUser }) {
  return (
    <>
      <PageHeader
        eyebrow={user.workspaceName}
        title="Retrieval"
        description="One query, ranked four ways: vector, keyword, fused and reranked, side by side. Only chunks your groups can read appear in any column."
      />
      <RetrievalDebugger />
    </>
  );
}
