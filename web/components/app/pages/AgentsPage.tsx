import { Bot } from "lucide-react";

import { EmptyState, PageHeader } from "@/components/app/PageParts";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";

export function AgentsPage({ user }: { user: WorkspaceUser }) {
  return (
    <>
      <PageHeader eyebrow={user.workspaceName} title="Agents" description="Machine clients that call this workspace's tools over MCP." />
      <EmptyState icon={<Bot />} title="Not built yet" description="Agent credentials land with the MCP endpoint." />
    </>
  );
}
