import { KeyRound } from "lucide-react";

import { EmptyState, PageHeader } from "@/components/app/PageParts";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";

export function GrantsPage({ user }: { user: WorkspaceUser }) {
  return (
    <>
      <PageHeader eyebrow={user.workspaceName} title="Grants" description="Which agent may call which tool. A tool without a grant does not exist for that agent." />
      <EmptyState icon={<KeyRound />} title="Not built yet" description="Grants land with the tool registry." />
    </>
  );
}
