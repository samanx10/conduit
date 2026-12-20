import { MessageSquareQuote } from "lucide-react";

import { EmptyState, PageHeader } from "@/components/app/PageParts";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";

export function AskPage({ user }: { user: WorkspaceUser }) {
  return (
    <>
      <PageHeader eyebrow={user.workspaceName} title="Ask" description="Questions answered from this workspace's documents, every claim cited to a chunk." />
      <EmptyState icon={<MessageSquareQuote />} title="Not built yet" description="Cited answers land with the answer endpoint." />
    </>
  );
}
