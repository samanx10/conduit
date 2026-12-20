import { KeyRound } from "lucide-react";
import Link from "next/link";
import { Suspense } from "react";

import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { GrantToggle } from "@/components/app/governance/GrantToggle";
import { EmptyState, PageHeader } from "@/components/app/PageParts";
import { Tag } from "@/components/app/StatusBadge";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { buttonVariants } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { listAgents, listTools } from "@/lib/governance";
import { plural } from "@/lib/format";

export function GrantsPage({ user }: { user: WorkspaceUser }) {
  return (
    <>
      <PageHeader
        eyebrow={user.workspaceName}
        title="Grants"
        description="Which agent may call which tool. A tool without a grant does not exist for that agent: it is missing from tools/list, and a call to it is DENIED and audited."
      />
      <Suspense fallback={<Skeleton className="h-48 w-full" />}>
        <GrantMatrix />
      </Suspense>
    </>
  );
}

async function GrantMatrix() {
  const [agentsResult, toolsResult] = await Promise.all([listAgents(), listTools()]);
  if (!agentsResult.ok) return <ApiProblem status={agentsResult.status} error={agentsResult.error} next="/app/grants" />;
  if (!toolsResult.ok) return <ApiProblem status={toolsResult.status} error={toolsResult.error} next="/app/grants" />;

  const agents = agentsResult.data.agents.filter((a) => a.revoked_at === null);
  const revoked = agentsResult.data.agents.length - agents.length;
  const tools = toolsResult.data.tools;

  if (agents.length === 0) {
    return (
      <EmptyState
        icon={<KeyRound />}
        title="No active agents"
        description={revoked ? `${plural(revoked, "agent")} revoked. Grants need an active agent.` : "Grants attach a tool to an agent. Create an agent first."}
        action={
          <Link href="/app/agents" className={buttonVariants({ variant: "primary" })}>
            Create an agent
          </Link>
        }
      />
    );
  }

  return (
    <div className="flex flex-col gap-3">
      <Table>
        <TableHeader>
          <TableRow className="hover:bg-transparent">
            <TableHead>Agent</TableHead>
            {tools.map((tool) => (
              <TableHead key={tool.name} className="align-bottom whitespace-normal">
                <div className="font-mono text-xs text-fg">{tool.name}</div>
                <div className="mt-1 max-w-56 text-2xs leading-snug font-normal text-muted">{tool.description}</div>
                <div className="mt-1 flex flex-wrap gap-1 pb-1">
                  <Tag className={tool.risk === "high" ? "text-accent" : undefined}>{tool.risk} risk</Tag>
                  {!tool.available || !tool.enabled ? <Tag>unavailable</Tag> : null}
                </div>
              </TableHead>
            ))}
          </TableRow>
        </TableHeader>
        <TableBody>
          {agents.map((agent) => (
            <TableRow key={agent.id} className="align-top">
              <TableCell className="whitespace-normal">
                <div className="text-fg">{agent.name}</div>
                <div className="font-mono text-2xs text-muted">{agent.client_id}</div>
              </TableCell>
              {tools.map((tool) => (
                <TableCell key={tool.name}>
                  <GrantToggle
                    agentId={agent.id}
                    agentName={agent.name}
                    tool={tool.name}
                    granted={agent.grants.includes(tool.name)}
                  />
                </TableCell>
              ))}
            </TableRow>
          ))}
        </TableBody>
      </Table>
      {revoked ? <p className="text-xs text-muted">{plural(revoked, "revoked agent")} hidden.</p> : null}
    </div>
  );
}
