"use client";

import { Fragment, useId, useRef, useState } from "react";

import { unmanageAgent } from "@/app/app/governance-actions";
import { AgentActions } from "@/components/app/governance/AgentActions";
import { DriftNotice, ManagedBadge, UnmanageDialog } from "@/components/app/governance/Managed";
import { StatusDot, Tag } from "@/components/app/StatusBadge";
import { useCan } from "@/components/app/WorkspaceProvider";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Label } from "@/components/ui/label";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import type { ConnectUrls } from "@/lib/connect";
import { hasDrift } from "@/lib/config-as-code";
import { formatTimestamp } from "@/lib/format";
import { callCountsLabel, lastSeen } from "@/lib/governance-format";
import type { AgentRow } from "@/lib/governance";
import { cn } from "@/lib/utils";

/**
 * The agents of a workspace: who they are, what they may call, whether they
 * ever connected. An agent a config file manages has a badge; one changed
 * here since the file was applied also gets a notice row under it.
 */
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
  const canAdmin = useCan("admin");
  const [unmanaging, setUnmanaging] = useState(false);
  const badge = useRef<HTMLButtonElement>(null);
  const revoked = agent.revoked_at !== null;
  const seen = lastSeen(agent);
  // Revoked agents are out of every file's reach (contract: invisible to matching).
  const managed = revoked ? null : agent.managed;
  const drifted = hasDrift(managed);
  const onUnmanage = managed && canAdmin ? () => setUnmanaging(true) : undefined;
  return (
    <Fragment>
      <TableRow className={cn("align-top", drifted && "border-b-0")}>
        <TableCell className="whitespace-normal">
          <div className="text-fg">{agent.name}</div>
          <div className="font-mono text-2xs text-muted">{agent.client_id}</div>
          {managed ? (
            <ManagedBadge ref={badge} managed={managed} subject={agent.name} className="mt-1.5">
              {onUnmanage ? (
                <Button type="button" variant="link" size="sm" onClick={onUnmanage}>
                  Stop managing in code
                </Button>
              ) : null}
            </ManagedBadge>
          ) : null}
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
          <AgentActions agent={agent} urls={urls} tracebaseUrl={tracebaseUrl} workspaceGroups={workspaceGroups} onUnmanage={onUnmanage} />
          {managed ? (
            <UnmanageDialog
              open={unmanaging}
              onClose={() => setUnmanaging(false)}
              subject={agent.name}
              action={unmanageAgent}
              fields={{ agent_id: agent.id }}
              returnFocus={badge}
            />
          ) : null}
        </TableCell>
      </TableRow>
      {drifted ? (
        <TableRow className="hover:bg-transparent">
          <TableCell colSpan={5} className="pb-3 whitespace-normal">
            <DriftNotice managed={managed} />
          </TableCell>
        </TableRow>
      ) : null}
    </Fragment>
  );
}
