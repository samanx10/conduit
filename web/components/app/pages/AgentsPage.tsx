import { Bot } from "lucide-react";
import { Suspense } from "react";

import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { CodeBlock } from "@/components/app/governance/CodeBlock";
import { CreateAgentForm } from "@/components/app/governance/CreateAgentForm";
import { RevokeAgentButton } from "@/components/app/governance/RevokeAgentButton";
import { EmptyState, PageHeader, Section } from "@/components/app/PageParts";
import { StatusDot, Tag } from "@/components/app/StatusBadge";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { Skeleton } from "@/components/ui/skeleton";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { formatTimestamp } from "@/lib/format";
import { type AgentRow, gatewayPublicUrl, listAgents } from "@/lib/governance";
import { mcpConfigSnippet } from "@/lib/governance-format";

export function AgentsPage({ user }: { user: WorkspaceUser }) {
  const gatewayUrl = gatewayPublicUrl();
  return (
    <>
      <PageHeader
        eyebrow={user.workspaceName}
        title="Agents"
        description="Machine clients that call this workspace's tools over MCP. Each one only sees the tools it is granted."
      />
      <Section
        title="New agent"
        description="An agent gets a client id and a secret, trades them at /oauth/token for a token that lasts minutes, and calls /mcp with it."
      >
        <CreateAgentForm gatewayUrl={gatewayUrl} />
      </Section>
      <Section title="Agents" description="Revoked agents stay listed: their audit rows still point at them.">
        <Suspense fallback={<Skeleton className="h-40 w-full" />}>
          <AgentList gatewayUrl={gatewayUrl} />
        </Suspense>
      </Section>
    </>
  );
}

async function AgentList({ gatewayUrl }: { gatewayUrl: string }) {
  const result = await listAgents();
  if (!result.ok) return <ApiProblem status={result.status} error={result.error} next="/app/agents" />;
  const { agents } = result.data;
  if (agents.length === 0) {
    return (
      <EmptyState
        icon={<Bot />}
        title="No agents yet"
        description="Create one above, then grant it tools on the Grants page. Until then its tools/list holds only get_call_status, for polling its own held calls."
      />
    );
  }
  return (
    <Table>
      <TableHeader>
        <TableRow className="hover:bg-transparent">
          <TableHead>Agent</TableHead>
          <TableHead>Tools</TableHead>
          <TableHead>Created</TableHead>
          <TableHead>Status</TableHead>
          <TableHead className="text-right">
            <span className="sr-only">Actions</span>
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {agents.map((agent) => (
          <AgentTableRow key={agent.id} agent={agent} gatewayUrl={gatewayUrl} />
        ))}
      </TableBody>
    </Table>
  );
}

function AgentTableRow({ agent, gatewayUrl }: { agent: AgentRow; gatewayUrl: string }) {
  const revoked = agent.revoked_at !== null;
  const snippet = mcpConfigSnippet(gatewayUrl, agent.client_id);
  return (
    <TableRow className="align-top">
      <TableCell className="whitespace-normal">
        <div className="text-fg">{agent.name}</div>
        <div className="font-mono text-2xs text-muted">{agent.client_id}</div>
        {!revoked ? (
          <details className="mt-2 text-xs">
            <summary className="cursor-pointer text-muted hover:text-fg">Connect over MCP</summary>
            <div className="mt-3 grid max-w-xl gap-3">
              <CodeBlock label="Get a token" code={snippet.token} />
              <CodeBlock label="mcp.json" code={snippet.config} />
            </div>
          </details>
        ) : null}
      </TableCell>
      <TableCell className="whitespace-normal">
        {agent.grants.length ? (
          <div className="flex flex-wrap gap-1">
            {agent.grants.map((tool) => (
              <Tag key={tool} className="font-mono">
                {tool}
              </Tag>
            ))}
          </div>
        ) : (
          <span className="text-xs text-muted">None granted</span>
        )}
      </TableCell>
      <TableCell className="font-mono text-xs text-muted">{formatTimestamp(agent.created_at)}</TableCell>
      <TableCell>
        {revoked ? (
          <StatusDot dot="queued" label={`Revoked ${formatTimestamp(agent.revoked_at ?? "")}`} />
        ) : (
          <StatusDot dot="pass" label="Active" />
        )}
      </TableCell>
      <TableCell className="text-right">{revoked ? null : <RevokeAgentButton agentId={agent.id} name={agent.name} />}</TableCell>
    </TableRow>
  );
}
