import { ScrollText } from "lucide-react";

import { EmptyState, PageHeader } from "@/components/app/PageParts";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";

export function AuditPage({ user }: { user: WorkspaceUser }) {
  return (
    <>
      <PageHeader eyebrow={user.workspaceName} title="Audit" description="One row per tool call: who asked, what was decided at each stage, how long it took." />
      <EmptyState icon={<ScrollText />} title="Not built yet" description="The audit log lands with the MCP pipeline." />
    </>
  );
}
