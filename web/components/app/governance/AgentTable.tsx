"use client";

import { useId, useState } from "react";

import { AgentActions } from "@/components/app/governance/AgentActions";
import { StatusDot, Tag } from "@/components/app/StatusBadge";
import { Checkbox } from "@/components/ui/checkbox";
import { Label } from "@/components/ui/label";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import type { ConnectUrls } from "@/lib/connect";
import { formatTimestamp } from "@/lib/format";
import { callCountsLabel, lastSeen } from "@/lib/governance-format";
import type { AgentRow } from "@/lib/governance";

/** The agents of a workspace: who they are, what they may call, whether they ever connected. */
export function AgentTable({
  agents,
  urls,
  tracebaseUrl,
  workspaceGroups = [],
}: {
  agents: AgentRow[];
  urls: ConnectUrls;
  tracebaseUrl: string;
  workspaceGroups?: readonly string[];
}) {
  const revokedCount = agents.filter((a) => a.revoked_at !== null).length;
  const [hideRevoked, setHideRevoked] = useState(true);
  const toggleId = useId();
  const shown = hideRevoked ? agents.filter((a) => a.revoked_at === null) : agents;

  return (
    <div className="grid gap-3">
      {revokedCount > 0 ? (
        <div className="flex items-center gap-2">
          <Checkbox id={toggleId} checked={hideRevoked} onCheckedChange={(v) => setHideRevoked(v === true)} />
          <Label htmlFor={toggleId} className="text-13 font-normal text-muted">
            Hide {revokedCount} revoked
          </Label>
        </div>
      ) : null}
      {shown.length === 0 ? (
        <p className="text-13 text-muted">Every agent here is revoked.</p>
      ) : (
        <Table>
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead>Agent</TableHead>
              <TableHead>Tools</TableHead>
              <TableHead>Last seen</TableHead>
              <TableHead>Status</TableHead>
              <TableHead className="text-right">
                <span className="sr-only">Actions</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {shown.map((agent) => (
              <AgentTableRow key={agent.id} agent={agent} urls={urls} tracebaseUrl={tracebaseUrl} workspaceGroups={workspaceGroups} />
            ))}
          </TableBody>
        </Table>
      )}
    </div>
  );
}

function AgentTableRow({
  agent,
  urls,
  tracebaseUrl,
  workspaceGroups,
}: {
  agent: AgentRow;
  urls: ConnectUrls;
  tracebaseUrl: string;
  workspaceGroups: readonly string[];
}) {
  const revoked = agent.revoked_at !== null;
  const seen = lastSeen(agent);
  return (
    <TableRow className="align-top">
      <TableCell className="whitespace-normal">
        <div className="text-fg">{agent.name}</div>
        <div className="font-mono text-2xs text-muted">{agent.client_id}</div>
        {agent.description ? <div className="mt-1 max-w-xs text-xs text-muted">{agent.description}</div> : null}
        {agent.groups.length ? (
          <div className="mt-1.5 flex flex-wrap items-center gap-1">
            <span className="text-2xs text-muted">Groups</span>
            {agent.groups.map((g) => (
              <Tag key={g}>{g}</Tag>
            ))}
          </div>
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
      <TableCell className="whitespace-normal">
        {seen ? (
          <>
            <div className="font-mono text-xs text-fg">{formatTimestamp(seen)}</div>
            <div className="text-xs text-muted">{callCountsLabel(agent.calls_24h)}</div>
          </>
        ) : revoked ? (
          <span className="text-xs text-muted">Never connected</span>
        ) : (
          <div className="max-w-56 text-xs text-muted">
            <span className="text-fg">Never connected.</span> Open its menu for how to connect, or test it.
          </div>
        )}
        {agent.active_mcp_keys > 0 ? (
          <div className="mt-1 text-2xs text-muted">
            {agent.active_mcp_keys} MCP {agent.active_mcp_keys === 1 ? "key" : "keys"}
          </div>
        ) : null}
      </TableCell>
      <TableCell>
        {revoked ? (
          <StatusDot dot="queued" label={`Revoked ${formatTimestamp(agent.revoked_at ?? "")}`} />
        ) : (
          <>
            <StatusDot dot="pass" label="Active" />
            {agent.old_secret_valid_until ? (
              <div className="mt-1 text-2xs text-muted">Old secret works until {formatTimestamp(agent.old_secret_valid_until)}</div>
            ) : null}
          </>
        )}
      </TableCell>
      <TableCell className="text-right">
        <AgentActions agent={agent} urls={urls} tracebaseUrl={tracebaseUrl} workspaceGroups={workspaceGroups} />
      </TableCell>
    </TableRow>
  );
}
