import { Bot } from "lucide-react";
import { Suspense } from "react";

import { AgentTable } from "@/components/app/governance/AgentTable";
import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { CreateAgentForm } from "@/components/app/governance/CreateAgentForm";
import { EmptyState, PageHeader, Section } from "@/components/app/PageParts";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { Skeleton } from "@/components/ui/skeleton";
import { getConnectUrls, listAgents, listPresets, listTools, tracebaseWebUrl } from "@/lib/governance";
import { listGroups } from "@/lib/workspace-db";

export function AgentsPage({ user }: { user: WorkspaceUser }) {
  return (
    <>
      <PageHeader
        eyebrow={user.workspaceName}
        title="Agents"
        description="Machine clients that call this workspace's tools over MCP. Each one sees only the tools it is granted, and every call is checked and audited."
      />
      <Section
        title="New agent"
        description="Pick what it should do. It gets its tools, a client secret and an MCP key in one step, with the config for each client."
      >
        <Suspense fallback={<Skeleton className="h-64 w-full" />}>
          <NewAgent user={user} />
        </Suspense>
      </Section>
      <Section title="Agents" description="Revoked agents stay listed: their audit rows still point at them.">
        <Suspense fallback={<Skeleton className="h-40 w-full" />}>
          <AgentList user={user} />
        </Suspense>
      </Section>
    </>
  );
}

/** Slugs of the workspace's groups, for the agents' "Document groups" (none in the demo). */
async function workspaceGroups(user: WorkspaceUser): Promise<string[]> {
  if (user.isDemo) return [];
  return (await listGroups(user.workspaceId)).map((g) => g.slug);
}

async function NewAgent({ user }: { user: WorkspaceUser }) {
  const [presets, tools, groups] = await Promise.all([listPresets(), listTools(), workspaceGroups(user)]);
  if (!presets.ok) return <ApiProblem status={presets.status} error={presets.error} next="/app/agents" />;
  if (!tools.ok) return <ApiProblem status={tools.status} error={tools.error} next="/app/agents" />;
  return <CreateAgentForm presets={presets.data.presets} tools={tools.data.tools} tracebaseUrl={tracebaseWebUrl()} workspaceGroups={groups} />;
}

async function AgentList({ user }: { user: WorkspaceUser }) {
  const [result, urls, groups] = await Promise.all([listAgents(), getConnectUrls(), workspaceGroups(user)]);
  if (!result.ok) return <ApiProblem status={result.status} error={result.error} next="/app/agents" />;
  const { agents } = result.data;
  if (agents.length === 0) {
    return (
      <EmptyState
        icon={<Bot />}
        title="No agents yet"
        description="Create one above. It can call tools as soon as it connects; you can change its tools later on the Grants page."
      />
    );
  }
  return <AgentTable agents={agents} urls={urls} tracebaseUrl={tracebaseWebUrl()} workspaceGroups={groups} />;
}
