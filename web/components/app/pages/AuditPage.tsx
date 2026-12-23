import { ScrollText } from "lucide-react";
import Link from "next/link";
import { Suspense } from "react";

import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { EmptyState, PageHeader } from "@/components/app/PageParts";
import { DecisionBadge, Tag } from "@/components/app/StatusBadge";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { Button, buttonVariants } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { fieldStyles } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { DECISIONS, isDecision } from "@/lib/decisions";
import { formatTimestamp } from "@/lib/format";
import { type AgentRow, type AuditEvent, listAgents, listAudit, listTools } from "@/lib/governance";
import {
  type AuditFilters,
  auditQuery,
  formatMicros,
  orderedStages,
  overheadMicros,
  parseAuditFilters,
  suppressedLabel,
} from "@/lib/governance-format";
import { cn } from "@/lib/utils";

type SearchParams = Promise<Record<string, string | string[] | undefined>>;

export function AuditPage({ user, searchParams }: { user: WorkspaceUser; searchParams: SearchParams }) {
  return (
    <>
      <PageHeader
        eyebrow={user.workspaceName}
        title="Audit"
        description="Every tool call, allowed or not: which agent, what was decided at which stage, and how long each stage took. Repeated refusals of one kind within a minute share a row that counts them. Append-only."
      />
      <Suspense fallback={<Skeleton className="h-64 w-full" />}>
        <AuditLog searchParams={searchParams} />
      </Suspense>
    </>
  );
}

async function AuditLog({ searchParams }: { searchParams: SearchParams }) {
  const filters = parseAuditFilters(await searchParams);
  const [events, agents, tools] = await Promise.all([listAudit(filters), listAgents(), listTools()]);
  if (!events.ok) return <ApiProblem status={events.status} error={events.error} next="/app/audit" />;
  const agentList = agents.ok ? agents.data.agents : [];
  const toolNames = tools.ok ? tools.data.tools.map((t) => t.name) : [];
  const names = new Map(agentList.map((a) => [a.id, a.name]));
  const { events: rows, next_cursor } = events.data;
  const filtered = Boolean(filters.agent_id || filters.tool || filters.decision || filters.trace_id);

  return (
    <div className="flex flex-col gap-4">
      <FilterBar filters={filters} agents={agentList} tools={toolNames} />
      {rows.length === 0 ? (
        <EmptyState
          icon={<ScrollText />}
          title={filtered ? "No calls match these filters" : "No tool calls yet"}
          description={
            filtered
              ? "Widen the filters, or clear them to see every call."
              : "Every call an agent makes through /mcp lands here, including the ones the pipeline refuses."
          }
          action={
            filtered ? (
              <Link href="/app/audit" className={buttonVariants({ variant: "secondary" })}>
                Clear filters
              </Link>
            ) : undefined
          }
        />
      ) : (
        <>
          <div className="overflow-hidden rounded-md border border-line bg-surface">
            <div className="hidden grid-cols-[9.5rem_minmax(0,1fr)_minmax(0,1fr)_9rem_5.5rem_5.5rem] gap-3 border-b border-line px-3 py-2 text-xs text-muted md:grid">
              <span>Time</span>
              <span>Agent · tool</span>
              <span>Trace</span>
              <span>Decision</span>
              <span className="text-right">Total</span>
              <span className="text-right">Overhead</span>
            </div>
            <ol className="divide-y divide-line">
              {rows.map((event) => (
                <li key={event.id}>
                  <AuditRow event={event} agentName={names.get(event.agent_id)} />
                </li>
              ))}
            </ol>
          </div>
          <nav aria-label="Audit pages" className="flex items-center justify-between gap-2 text-sm">
            {filters.cursor ? (
              <Link href={`/app/audit${auditQuery({ ...filters, cursor: undefined })}`} className="text-accent underline-offset-4 hover:underline">
                Newest
              </Link>
            ) : (
              <span />
            )}
            {next_cursor ? (
              <Link href={`/app/audit${auditQuery({ ...filters, cursor: next_cursor })}`} className={buttonVariants({ variant: "secondary", size: "sm" })}>
                Older calls
              </Link>
            ) : (
              <span className="text-xs text-muted">End of the log</span>
            )}
          </nav>
        </>
      )}
    </div>
  );
}

function FilterBar({ filters, agents, tools }: { filters: AuditFilters; agents: AgentRow[]; tools: string[] }) {
  const select = cn(fieldStyles, "h-8 pr-6");
  return (
    <form method="get" action="/app/audit" className="flex flex-wrap items-end gap-2" aria-label="Filter the audit log">
      <label className="flex flex-col gap-1 text-xs text-muted">
        Agent
        <select name="agent_id" defaultValue={filters.agent_id ?? ""} className={cn(select, "w-44")}>
          <option value="">All agents</option>
          {agents.map((a) => (
            <option key={a.id} value={a.id}>
              {a.name}
              {a.revoked_at ? " (revoked)" : ""}
            </option>
          ))}
        </select>
      </label>
      <label className="flex flex-col gap-1 text-xs text-muted">
        Tool
        <select name="tool" defaultValue={filters.tool ?? ""} className={cn(select, "w-44 font-mono")}>
          <option value="">All tools</option>
          {tools.map((t) => (
            <option key={t} value={t}>
              {t}
            </option>
          ))}
        </select>
      </label>
      <label className="flex flex-col gap-1 text-xs text-muted">
        Decision
        <select name="decision" defaultValue={filters.decision ?? ""} className={cn(select, "w-44 font-mono")}>
          <option value="">All decisions</option>
          {[...DECISIONS, "ERROR"].map((d) => (
            <option key={d} value={d}>
              {d}
            </option>
          ))}
        </select>
      </label>
      <label className="flex flex-col gap-1 text-xs text-muted">
        Trace id
        <Input name="trace_id" defaultValue={filters.trace_id ?? ""} placeholder="from _meta.trace_id" className="w-52 font-mono text-xs" />
      </label>
      <Button type="submit" variant="primary">
        Apply
      </Button>
      <Link href="/app/audit" className={buttonVariants({ variant: "ghost" })}>
        Clear
      </Link>
    </form>
  );
}

function AuditRow({ event, agentName }: { event: AuditEvent; agentName: string | undefined }) {
  const stages = orderedStages(event.stage_us);
  const more = suppressedLabel(event.suppressed_count);
  const slowest = Math.max(1, ...stages.map(([, us]) => us));
  return (
    <details className="group">
      <summary className="grid cursor-pointer list-none grid-cols-2 gap-x-3 gap-y-1 px-3 py-2.5 text-sm hover:bg-raised md:grid-cols-[9.5rem_minmax(0,1fr)_minmax(0,1fr)_9rem_5.5rem_5.5rem] md:items-center">
        <span className="font-mono text-xs text-muted">{formatTimestamp(event.created_at).replace(" UTC", "")}</span>
        <span className="min-w-0 truncate">
          <span className="text-fg">{agentName ?? event.agent_id.slice(0, 8)}</span>
          <span className="text-dim"> · </span>
          <span className="font-mono text-xs text-fg">{event.tool}</span>
        </span>
        <span className="min-w-0 truncate font-mono text-xs text-muted">{event.trace_id ?? "—"}</span>
        <span className="flex flex-wrap items-center gap-1">
          {isDecision(event.decision) ? <DecisionBadge decision={event.decision} /> : <Tag className="font-mono">{event.decision}</Tag>}
          {/* ALLOWED means the gateway let the call through; the tool itself can
              still come back empty (NOT_FOUND). Say so in the row, not only in
              the expanded detail, so it never reads as a clean success. */}
          {event.decision === "ALLOWED" && event.error ? (
            <Tag className="font-mono text-warn">
              {/not found/i.test(event.error) ? "tool: not found" : "tool error"}
            </Tag>
          ) : null}
          {more ? (
            <span className="text-xs text-muted" title="Identical refusals in the same minute are counted into this row instead of getting rows of their own">
              {more}
            </span>
          ) : null}
        </span>
        <span className="font-mono text-xs text-muted md:text-right">{formatMicros(event.total_us)}</span>
        <span className="font-mono text-xs text-muted md:text-right">{formatMicros(overheadMicros(event.stage_us))}</span>
      </summary>
      <div className="grid gap-5 border-t border-line bg-sunken px-3 py-4 md:grid-cols-2">
        <div className="min-w-0">
          <h4 className="text-xs font-medium text-fg">Decided at {event.stage}</h4>
          <p className="sr-only">Stage timings. The audit write itself is not included: a row cannot time its own insert.</p>
          {event.reason || event.error ? (
            <p className="mt-1 text-xs text-muted">
              {event.reason}
              {event.error && event.error !== event.reason ? (
                <span className="block font-mono text-2xs">{event.error}</span>
              ) : null}
            </p>
          ) : null}
          <table className="mt-3 w-full text-xs">
            <caption className="sr-only">Time per pipeline stage</caption>
            <tbody>
              {stages.map(([name, us]) => (
                <tr key={name}>
                  <th scope="row" className="w-24 py-0.5 text-left font-mono font-normal text-muted">
                    {name}
                  </th>
                  <td className="py-0.5">
                    <span
                      aria-hidden="true"
                      className={cn("block h-1.5 rounded-full", name === event.stage ? "bg-accent" : "bg-line-strong")}
                      style={{ width: `${Math.max(2, (us / slowest) * 100)}%` }}
                    />
                  </td>
                  <td className="w-20 py-0.5 text-right font-mono text-fg">{formatMicros(us)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        <div className="min-w-0">
          <h4 className="text-xs font-medium text-fg">Arguments (redacted)</h4>
          <pre className="mt-2 max-h-48 overflow-auto rounded-sm bg-surface p-2 font-mono text-2xs text-fg">
            {JSON.stringify(event.args ?? {}, null, 2)}
          </pre>
          <p className="mt-2 font-mono text-2xs text-muted">audit #{event.id} · agent {event.agent_id}</p>
          {more ? (
            <p className="mt-1 text-2xs text-muted">
              This row is the first of its kind this minute; {event.suppressed_count.toLocaleString("en-US")} later
              identical refusals were counted here instead of logged one by one.
            </p>
          ) : null}
        </div>
      </div>
    </details>
  );
}
