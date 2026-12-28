import { Suspense } from "react";

import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { DemoLock } from "@/components/app/DemoLock";
import { ModelKeyForm } from "@/components/app/knowledge/ModelKeyForm";
import { PageHeader, Section } from "@/components/app/PageParts";
import { ApiKeysSection } from "@/components/app/settings/ApiKeys";
import { ConfigAsCodeSection } from "@/components/app/settings/ConfigAsCode";
import { GroupsSection } from "@/components/app/settings/Groups";
import { MembersSection } from "@/components/app/settings/Members";
import { Notifications } from "@/components/app/settings/Notifications";
import { Retention } from "@/components/app/settings/Retention";
import { SampleData } from "@/components/app/settings/SampleData";
import { EmbeddingsSection } from "@/components/app/settings/Embeddings";
import { DeleteWorkspaceSection, WorkspaceSection } from "@/components/app/settings/Workspace";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { Skeleton } from "@/components/ui/skeleton";
import { apiGet } from "@/lib/api";
import type { ModelKey } from "@/lib/knowledge";
import { listMembers } from "@/lib/workspace-db";

/**
 * Settings is a list of sections (Phase 8 plan 2.3): each lives in
 * components/app/settings/ and is added here with one line.
 */
export async function SettingsPage({ user, slackStatus }: { user: WorkspaceUser; slackStatus?: string }) {
  return (
    <>
      <PageHeader eyebrow={user.workspaceName} title="Settings" />
      <WorkspaceSection user={user} />
      <MembersSection user={user} />
      <GroupsSection user={user} />
      <AnswerModelSection />
      <ApiKeysSection user={user} />
      <ConfigAsCodeSection />
      <EmbeddingsSection user={user} />
      <Section
        title="Sample data"
        description="A fictional company's people and accounts, for trying lookup_user and reset_password."
      >
        <Suspense fallback={<Skeleton className="h-24 w-full" />}>
          <SampleData />
        </Suspense>
      </Section>
      <NotificationsSection user={user} slackStatus={slackStatus} />
      <Retention />
      <DeleteWorkspaceSection user={user} />
    </>
  );
}

async function AnswerModelSection() {
  const key = await apiGet<ModelKey>("/v1/settings/model-key");
  return (
    <Section
      title="Answer model"
      description="Bring your own provider key for cited answers. Stored encrypted, never shown again: only the last 4 characters."
    >
      {key.ok ? (
        <DemoLock min="admin" className="w-full">
          <ModelKeyForm current={key.data} />
        </DemoLock>
      ) : (
        <ApiProblem status={key.status} error={key.error} code={key.code} requestId={key.requestId} next="/app/settings" />
      )}
    </Section>
  );
}

/**
 * Email channels start with the people who can approve (assumption A12): the
 * workspace's owners and admins. The demo workspace has no members list.
 */
async function NotificationsSection({ user, slackStatus }: { user: WorkspaceUser; slackStatus?: string }) {
  const members = user.isDemo ? [] : await listMembers(user.workspaceId);
  const approvers = members.filter((m) => m.role === "owner" || m.role === "admin").map((m) => m.email);
  return <Notifications slackStatus={slackStatus} approverEmails={approvers.length > 0 ? approvers : undefined} />;
}
