"use client";

import { Check, ChevronDown, Info, Search } from "lucide-react";
import { useId, useState, useTransition } from "react";

import { batchGrants, type GrantChange } from "@/app/app/governance-actions";
import { CodeBlock } from "@/components/app/governance/CodeBlock";
import { ManagedBadge } from "@/components/app/governance/Managed";
import { Tag } from "@/components/app/StatusBadge";
import { useCan } from "@/components/app/WorkspaceProvider";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { NEXT_APPLY } from "@/lib/config-as-code";
import { exampleCall, grantBlockedReason, SAMPLE_TOOLS, schemaFields } from "@/lib/governance-format";
import type { AgentRow, ToolRow } from "@/lib/governance";
import { groupByServer } from "@/lib/upstreams";
import { cn } from "@/lib/utils";

/**
 * Agents x tools (audit CUX-06). Each cell grants or removes one tool; a
 * high-risk grant asks first. Row and column menus change many cells in one
 * all-or-nothing request. A cell that can't change says why. Agents a config
 * file manages can still change here; the change shows as drift.
 */
export function GrantMatrix({ agents, tools: registry }: { agents: AgentRow[]; tools: ToolRow[] }) {
  // Columns of one server sit together, after the built-in tools.
  const tools = groupByServer(registry).flatMap(([, rows]) => rows);
  const canAdmin = useCan("admin");
  const [filter, setFilter] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [pending, start] = useTransition();
  const [busy, setBusy] = useState<string | null>(null);
  const filterId = useId();

  const needle = filter.trim().toLowerCase();
  const shown = needle
    ? agents.filter((a) => a.name.toLowerCase().includes(needle) || a.client_id.toLowerCase().includes(needle))
    : agents;
  const grantable = (t: ToolRow) => t.available && t.enabled;

  function apply(key: string, changes: GrantChange[]) {
    if (changes.length === 0) return;
    setBusy(key);
    start(async () => {
      setError(null);
      const res = await batchGrants(changes);
      if (!res.ok) setError(res.error);
      setBusy(null);
    });
  }

  function rowChanges(agent: AgentRow, grant: boolean): GrantChange[] {
    return tools
      .filter((t) => (grant ? grantable(t) && !agent.grants.includes(t.name) : agent.grants.includes(t.name)))
      .map((t) => ({ agent_id: agent.id, tool: t.name, grant }));
  }

  function columnChanges(tool: ToolRow, grant: boolean): GrantChange[] {
    return shown
      .filter((a) => (grant ? !a.grants.includes(tool.name) : a.grants.includes(tool.name)))
      .map((a) => ({ agent_id: a.id, tool: tool.name, grant }));
  }

  const sample = tools.some((t) => SAMPLE_TOOLS.includes(t.name));
  const anyManaged = shown.some((a) => a.managed);

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="relative w-full max-w-64">
          <label htmlFor={filterId} className="sr-only">
            Filter agents by name
          </label>
          <Search aria-hidden="true" className="pointer-events-none absolute top-2 left-2.5 size-4 text-dim" />
          <Input
            id={filterId}
            type="search"
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
            placeholder="Filter agents"
            className="pl-8"
            autoComplete="off"
          />
        </div>
        <p aria-live="polite" className="text-xs text-muted">
          {needle ? `${shown.length} of ${agents.length} agents` : null}
          {pending ? " Saving…" : null}
        </p>
      </div>
      <p role="alert" className="text-sm text-danger empty:hidden">
        {error}
      </p>
      {!canAdmin ? <p className="text-xs text-muted">You can see grants. Changing them needs the admin role.</p> : null}
      {canAdmin && anyManaged ? (
        <p className="text-xs text-muted">Agents managed in code get their grants from a file. You can still change them here. {NEXT_APPLY}</p>
      ) : null}
      <Table className="border-separate border-spacing-0">
        <TableHeader>
          <TableRow className="hover:bg-transparent">
            <TableHead className="sticky left-0 z-[2] min-w-48 border-b border-line-strong bg-bg">Agent</TableHead>
            {tools.map((tool) => (
              <TableHead key={tool.name} className="border-b border-line-strong align-bottom whitespace-normal">
                {tool.server ? <div className="font-mono text-2xs font-normal text-muted">{tool.server}</div> : null}
                <div className="flex items-start gap-1">
                  <span className={cn("font-mono text-xs text-fg", tool.server ? "wrap-anywhere" : "whitespace-nowrap")}>{tool.server ? tool.name.slice(tool.server.length + 2) : tool.name}</span>
                  <ToolDetails tool={tool} />
                </div>
                <div className="mt-1 line-clamp-4 max-w-56 wrap-anywhere text-2xs leading-snug font-normal text-muted">{tool.description}</div>
                <div className="mt-1 flex flex-wrap gap-1 pb-1">
                  {tool.effective_risk === "high" ? <Tag className="border-accent-line text-accent">needs approval</Tag> : <Tag>low risk</Tag>}
                  {SAMPLE_TOOLS.includes(tool.name) ? <Tag>mock data</Tag> : null}
                  {!grantable(tool) ? <Tag>unavailable</Tag> : null}
                </div>
                {canAdmin ? (
                  <BulkMenu
                    label={`All agents for ${tool.name}`}
                    grantCount={grantable(tool) ? columnChanges(tool, true).length : 0}
                    removeCount={columnChanges(tool, false).length}
                    busy={busy === `col:${tool.name}`}
                    onGrant={() => {
                      if (tool.effective_risk === "high" && !confirmHighRisk(tool.name, columnChanges(tool, true).length)) return;
                      apply(`col:${tool.name}`, columnChanges(tool, true));
                    }}
                    onRemove={() => apply(`col:${tool.name}`, columnChanges(tool, false))}
                    scope={needle ? "the agents shown" : "every agent"}
                  />
                ) : null}
              </TableHead>
            ))}
          </TableRow>
        </TableHeader>
        <TableBody>
          {shown.map((agent) => (
            <TableRow key={agent.id} className="group align-top">
              <TableCell className="sticky left-0 z-[1] min-w-48 border-b border-line bg-bg whitespace-normal group-hover:bg-raised">
                <div className="flex items-start justify-between gap-2">
                  <div>
                    <div className="text-fg">{agent.name}</div>
                    <div className="font-mono text-2xs text-muted">{agent.client_id}</div>
                    {agent.managed ? <ManagedBadge managed={agent.managed} subject={agent.name} className="mt-1" /> : null}
                  </div>
                  {canAdmin ? (
                    <BulkMenu
                      label={`All tools for ${agent.name}`}
                      grantCount={rowChanges(agent, true).length}
                      removeCount={rowChanges(agent, false).length}
                      busy={busy === `row:${agent.id}`}
                      onGrant={() => {
                        const changes = rowChanges(agent, true);
                        const high = changes.filter((c) => tools.find((t) => t.name === c.tool)?.effective_risk === "high");
                        if (high.length && !confirmHighRisk(high.map((c) => c.tool).join(", "), 1)) return;
                        apply(`row:${agent.id}`, changes);
                      }}
                      onRemove={() => apply(`row:${agent.id}`, rowChanges(agent, false))}
                      scope="this agent"
                    />
                  ) : null}
                </div>
              </TableCell>
              {tools.map((tool) => (
                <TableCell key={tool.name} className="border-b border-line">
                  <GrantCell
                    agent={agent}
                    tool={tool}
                    granted={agent.grants.includes(tool.name)}
                    canAdmin={canAdmin}
                    busy={busy === `cell:${agent.id}:${tool.name}`}
                    onChange={(grant) => apply(`cell:${agent.id}:${tool.name}`, [{ agent_id: agent.id, tool: tool.name, grant }])}
                  />
                </TableCell>
              ))}
            </TableRow>
          ))}
        </TableBody>
      </Table>
      {shown.length === 0 ? <p className="text-13 text-muted">No agent matches “{filter}”.</p> : null}
      {sample ? (
        <p className="text-xs text-muted">
          Tools tagged mock data are sample tools: they act on a fictional company&apos;s directory and accounts, not on a real system.
          Add or remove its people under Settings.
        </p>
      ) : null}
    </div>
  );
}

function confirmHighRisk(what: string, agents: number): boolean {
  return window.confirm(
    `${what} needs approval: each call waits until a person approves it, then runs once. Grant it${agents > 1 ? ` to ${agents} agents` : ""}?`,
  );
}

function GrantCell({
  agent,
  tool,
  granted,
  canAdmin,
  busy,
  onChange,
}: {
  agent: AgentRow;
  tool: ToolRow;
  granted: boolean;
  canAdmin: boolean;
  busy: boolean;
  onChange: (grant: boolean) => void;
}) {
  const [confirming, setConfirming] = useState(false);
  const reason = grantBlockedReason(tool, granted, canAdmin);
  const reasonId = useId();
  const label = `${granted ? "Granted" : "Grant"} ${tool.name} for ${agent.name}`;
  const button = (
    <Button
      type="button"
      size="sm"
      variant={granted ? "secondary" : "ghost"}
      aria-pressed={granted}
      aria-label={label}
      aria-describedby={reason ? reasonId : undefined}
      disabled={busy || reason !== null}
      onClick={tool.effective_risk === "high" && !granted ? undefined : () => onChange(!granted)}
      className={cn(
        "min-w-28 justify-start font-mono text-xs",
        granted ? "text-fg" : "border border-dashed border-line-strong text-muted",
        busy && "opacity-60",
      )}
    >
      {granted ? <Check aria-hidden="true" className="text-ok" /> : null}
      {busy ? "Saving…" : granted ? "Granted" : "Grant"}
    </Button>
  );

  return (
    <div className="flex flex-col items-start gap-1">
      {tool.effective_risk === "high" && !granted && reason === null ? (
        <Popover open={confirming} onOpenChange={setConfirming}>
          <PopoverTrigger asChild>{button}</PopoverTrigger>
          <PopoverContent align="start" aria-label={`Grant ${tool.name}?`} className="grid gap-3">
            <p className="text-13 text-fg">
              Grant <span className="font-mono">{tool.name}</span> to {agent.name}?
            </p>
            <p className="text-xs text-muted">
              It needs approval: each call waits in Approvals until a person approves it, then runs once with the same arguments.
            </p>
            <div className="flex justify-end gap-2">
              <Button size="sm" onClick={() => setConfirming(false)}>
                Cancel
              </Button>
              <Button
                size="sm"
                variant="primary"
                onClick={() => {
                  setConfirming(false);
                  onChange(true);
                }}
              >
                Grant
              </Button>
            </div>
          </PopoverContent>
        </Popover>
      ) : (
        button
      )}
      {reason && canAdmin ? (
        <span id={reasonId} className="max-w-32 text-2xs leading-snug text-muted">
          {reason}
        </span>
      ) : reason ? (
        <span id={reasonId} className="sr-only">
          {reason}
        </span>
      ) : null}
    </div>
  );
}

function BulkMenu({
  label,
  grantCount,
  removeCount,
  busy,
  onGrant,
  onRemove,
  scope,
}: {
  label: string;
  grantCount: number;
  removeCount: number;
  busy: boolean;
  onGrant: () => void;
  onRemove: () => void;
  scope: string;
}) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="sm" aria-label={label} disabled={busy} className="mt-1 h-6 px-1.5 text-xs font-normal">
          {busy ? "Saving…" : "All"}
          <ChevronDown aria-hidden="true" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start">
        <DropdownMenuLabel className="text-xs font-normal text-muted">{label}</DropdownMenuLabel>
        <DropdownMenuSeparator />
        <DropdownMenuItem disabled={grantCount === 0} onSelect={onGrant}>
          Grant to {scope} ({grantCount})
        </DropdownMenuItem>
        <DropdownMenuItem variant="destructive" disabled={removeCount === 0} onSelect={onRemove}>
          Remove from {scope} ({removeCount})
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

function ToolDetails({ tool }: { tool: ToolRow }) {
  const fields = schemaFields(tool.input_schema);
  return (
    <Popover>
      <PopoverTrigger asChild>
        <Button variant="ghost" size="icon-sm" className="-mt-1 size-5" aria-label={`Details of ${tool.name}`}>
          <Info aria-hidden="true" className="size-3.5" />
        </Button>
      </PopoverTrigger>
      <PopoverContent
        align="start"
        aria-label={`Details of ${tool.name}`}
        className="grid max-h-(--radix-popover-content-available-height) w-96 max-w-[calc(100vw-2rem)] gap-3 overflow-y-auto"
      >
        <div>
          <p className="font-mono text-13 text-fg">{tool.name}</p>
          <p className="mt-1 text-xs text-muted">{tool.description}</p>
        </div>
        {fields.length ? (
          <table className="w-full text-xs">
            <caption className="sr-only">Arguments</caption>
            <thead>
              <tr className="text-left text-dim">
                <th className="pb-1 font-medium">Argument</th>
                <th className="pb-1 font-medium">Type</th>
                <th className="pb-1 font-medium">Rules</th>
              </tr>
            </thead>
            <tbody>
              {fields.map((f) => (
                <tr key={f.name} className="align-top">
                  <td className="py-0.5 pr-2 font-mono whitespace-nowrap text-fg">
                    {f.name}
                    {f.required ? <span className="text-muted"> *</span> : null}
                  </td>
                  <td className="py-0.5 pr-2 text-muted">{f.type}</td>
                  <td className="py-0.5 break-all text-muted">{f.rules}</td>
                </tr>
              ))}
            </tbody>
          </table>
        ) : (
          <p className="text-xs text-muted">No arguments.</p>
        )}
        {fields.some((f) => f.required) ? <p className="text-2xs text-muted">* required</p> : null}
        <CodeBlock label="Example call" code={exampleCall(tool.name, tool.input_schema)} />
      </PopoverContent>
    </Popover>
  );
}
