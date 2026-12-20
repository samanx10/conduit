import { KeyRound } from "lucide-react";

import { EmptyState, PageHeader, Section } from "@/components/app/PageParts";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";

export function SettingsPage({ user }: { user: WorkspaceUser }) {
  return (
    <>
      <PageHeader eyebrow={user.workspaceName} title="Settings" />
      <Section title="Workspace" description="One workspace is one tenant. Every query is scoped to it by the gateway.">
        <dl className="grid grid-cols-[8rem_minmax(0,1fr)] gap-y-3 text-sm">
          <dt className="text-muted">Name</dt>
          <dd className="text-fg">{user.workspaceName ?? "—"}</dd>
          <dt className="text-muted">Tenant id</dt>
          <dd className="font-mono text-xs leading-5 text-fg">{user.workspaceId}</dd>
        </dl>
      </Section>
      <Section title="Answer model" description="Bring your own provider key for cited answers. Stored encrypted, shown as the last 4 characters.">
        <EmptyState icon={<KeyRound />} title="Not built yet" description="The key field lands with cited answers." />
      </Section>
    </>
  );
}
