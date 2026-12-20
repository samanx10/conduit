import { ShieldCheck } from "lucide-react";

import { EmptyState, PageHeader } from "@/components/app/PageParts";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";

export function ApprovalsPage({ user }: { user: WorkspaceUser }) {
  return (
    <>
      <PageHeader eyebrow={user.workspaceName} title="Approvals" description="High-risk tool calls held at the risk gate until a person decides." />
      <EmptyState icon={<ShieldCheck />} title="Not built yet" description="Held calls appear here once the risk gate is live." />
    </>
  );
}
