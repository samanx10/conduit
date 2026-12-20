import { AskForm } from "@/components/app/knowledge/AskForm";
import { PageHeader } from "@/components/app/PageParts";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { getModelKey } from "@/lib/knowledge-actions";

export async function AskPage({ user }: { user: WorkspaceUser }) {
  const key = await getModelKey();
  const model = key.ok && key.data.configured && key.data.provider ? key.data.provider : "fake";
  return (
    <>
      <PageHeader
        eyebrow={user.workspaceName}
        title="Ask"
        description="Questions answered from this workspace's documents, every claim cited to a chunk. When the documents don't cover it, the answer says so."
      />
      <AskForm model={model} />
    </>
  );
}
