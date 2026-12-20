import { ModelKeyForm } from "@/components/app/knowledge/ModelKeyForm";
import { PageHeader, Section } from "@/components/app/PageParts";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { getModelKey } from "@/lib/knowledge-actions";

export async function SettingsPage({ user }: { user: WorkspaceUser }) {
  const key = await getModelKey();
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
      <Section
        title="Answer model"
        description="Bring your own provider key for cited answers. Stored encrypted, never shown again: only the last 4 characters."
      >
        {key.ok ? (
          <ModelKeyForm current={key.data} />
        ) : (
          <p className="rounded-md border border-line p-4 text-sm text-muted">Gateway not reachable ({key.error}).</p>
        )}
      </Section>
    </>
  );
}
