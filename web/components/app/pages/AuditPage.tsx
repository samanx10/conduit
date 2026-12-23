import { ExternalLink, ScrollText } from "lucide-react";
import Link from "next/link";
import { Suspense } from "react";

import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { AuditTabs } from "@/components/app/oversight/AuditTabs";
import { AuditDecisionBadge } from "@/components/app/oversight/OutcomeBadge";
import { ExportLinks } from "@/components/app/oversight/ExportLinks";
import { LiveTail } from "@/components/app/oversight/LiveTail";
import { EmptyState, PageHeader } from "@/components/app/PageParts";
import { Tag } from "@/components/app/StatusBadge";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { Button, buttonVariants } from "@/components/ui/button";
import { fieldStyles, Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { approvalsHref, callerLabel, callerProduct, safeHttpUrl } from "@/lib/approvals-format";
import { type AdminEvent, type AuditEvent, listAdminEvents, listAuditEvents } from "@/lib/audit";
import {
  ACTION_GROUPS,
  actionLabel,
  AUDIT_DECISIONS,
  type AuditFilters,
  auditHref,
  exportHref,
  isFiltered,
  parseAuditFilters,
  proxyQuery,
  RANGE_PRESETS,
  repeatLabel,
  shortId,
  toLocalInput,
  withFilters,
} from "@/lib/audit-format";
import { formatTimestamp } from "@/lib/format";
import { type AgentRow, listAgents, listTools } from "@/lib/governance";
import { formatMicros, orderedStages, overheadMicros, suppressedLabel } from "@/lib/governance-format";
import { cn } from "@/lib/utils";

type SearchParams = Promise<Record<string, string | string[] | undefined>>;

export function AuditPage({ user, searchParams }: { user: WorkspaceUser; searchParams: SearchParams }) {
  return (
    <>
      <PageHeader
        eyebrow={user.workspaceName}
        title="Audit"
        description="Every tool call, allowed or not: which agent, what was decided at which stage, and how long each stage took. Repeated refusals of one kind within a minute share a row that counts them, and so do repeated status polls. Admin changes are on their own tab. Append-only."
      />
      <Suspense fallback={<Skeleton className="h-64 w-full" />}>
        <AuditLog searchParams={searchParams} />
      </Suspense>
    </>
  );
}

const linkStyle = "text-accent underline-offset-4 hover:underline";

async function AuditLog({ searchParams }: { searchParams: SearchParams }) {
  const filters = parseAuditFilters(await searchParams);
  return (
    <div className="flex flex-col gap-4">
      <AuditTabs view={filters.view} />
      {filters.view === "admin" ? <AdminLog filters={filters} /> : <CallLog filters={filters} />}
    </div>
  );
}

function Pager({ filters, next, end }: { filters: AuditFilters; next: string | null; end: string }) {
  return (
    <nav aria-label="Audit pages" className="flex items-center justify-between gap-2 text-sm">
      {filters.cursor ? (
        <Link href={auditHref({ ...filters, cursor: undefined })} className={linkStyle}>
          Newest
        </Link>
      ) : (
        <span />
      )}
      {next ? (
        <Link href={auditHref({ ...filters, cursor: next })} className={buttonVariants({ variant: "secondary", size: "sm" })}>
          Older
        </Link>
      ) : (
        <span className="text-xs text-muted">{end}</span>
      )}
    </nav>
  );
}

async function CallLog({ filters }: { filters: AuditFilters }) {
  const [events, agents, tools] = await Promise.all([listAuditEvents(filters), listAgents(), listTools()]);
  if (!events.ok) return <ApiProblem status={events.status} error={events.error} next={auditHref(filters)} />;
  const agentList = agents.ok ? agents.data.agents : [];
  const toolNames = tools.ok ? tools.data.tools.map((t) => t.name) : [];
  const names = new Map(agentList.map((a) => [a.id, a.name]));
  const { events: rows, next_cursor } = events.data;
  const filtered = isFiltered(filters);

  return (
    <>
      <CallFilters filters={filters} agents={agentList} tools={toolNames} />
      <div className="flex flex-wrap items-center justify-between gap-2">
        {!filters.cursor && rows.length > 0 ? <LiveTail newestId={rows[0].id} query={proxyQuery(filters)} /> : <span />}
        <ExportLinks csv={exportHref(filters, "csv")} ndjson={exportHref(filters, "ndjson")} />
      </div>
      {filters.call_id ? (
        <p className="text-sm text-muted">
          Every row for call <span className="font-mono text-xs text-fg">{filters.call_id}</span>, newest first.{" "}
          <Link href={approvalsHref("history", undefined, { call: filters.call_id })} className={linkStyle}>
            Open it in Approvals
          </Link>
        </p>
      ) : null}
      {rows.length === 0 ? (
        <EmptyState
          icon={<ScrollText />}
          title={filtered ? "No calls match these filters" : "No tool calls yet"}
          description={
            filtered
              ? "Widen the filters or the time range, or clear them to see every call."
              : "Every call an agent makes through /mcp lands here, including the ones the pipeline refuses."
          }
          action={
            filtered ? (
              <Link href={auditHref({ view: "calls", system: filters.system })} className={buttonVariants({ variant: "secondary" })}>
                Clear filters
              </Link>
            ) : undefined
          }
        />
      ) : (
        <>
          <div className="overflow-hidden rounded-md border border-line bg-surface">
            <div className="hidden grid-cols-[9.5rem_minmax(0,1fr)_minmax(0,1fr)_10rem_5.5rem_5.5rem] gap-3 border-b border-line px-3 py-2 text-xs text-muted md:grid">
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
                  <AuditRow event={event} agentName={names.get(event.agent_id)} filters={filters} />
                </li>
              ))}
            </ol>
          </div>
          <Pager filters={filters} next={next_cursor} end="End of the log" />
        </>
      )}
    </>
  );
}

function RangeFields({ filters }: { filters: AuditFilters }) {
  const select = cn(fieldStyles, "h-8 pr-6");
  return (
    <>
      <label className="flex flex-col gap-1 text-xs text-muted">
        Time
        <select name="range" defaultValue={filters.range ?? ""} className={cn(select, "w-40")}>
          <option value="">Any time</option>
          {RANGE_PRESETS.map((p) => (
            <option key={p.value} value={p.value}>
              {p.label}
            </option>
          ))}
          <option value="custom">Between (UTC)</option>
        </select>
      </label>
      <label className="flex flex-col gap-1 text-xs text-muted">
        From (UTC)
        <Input type="datetime-local" name="since" defaultValue={toLocalInput(filters.since)} className="w-48 text-xs" />
      </label>
      <label className="flex flex-col gap-1 text-xs text-muted">
        To (UTC)
        <Input type="datetime-local" name="until" defaultValue={toLocalInput(filters.until)} className="w-48 text-xs" />
      </label>
    </>
  );
}

function CallFilters({ filters, agents, tools }: { filters: AuditFilters; agents: AgentRow[]; tools: string[] }) {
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
          {AUDIT_DECISIONS.map((d) => (
            <option key={d} value={d}>
              {d}
            </option>
          ))}
        </select>
      </label>
      <RangeFields filters={filters} />
      <label className="flex flex-col gap-1 text-xs text-muted">
        Trace id
        <Input name="trace_id" defaultValue={filters.trace_id ?? ""} placeholder="a run id from the caller" className="w-44 font-mono text-xs" />
      </label>
      <label className="flex flex-col gap-1 text-xs text-muted">
        Call id
        <Input name="call_id" defaultValue={filters.call_id ?? ""} placeholder="a held call's id" className="w-44 font-mono text-xs" />
      </label>
      {filters.actor ? <input type="hidden" name="actor" value={filters.actor} /> : null}
      <label className="flex h-8 items-center gap-2 text-xs text-muted">
        <input type="checkbox" name="system" value="1" defaultChecked={filters.system} className="accent-[var(--color-fg)]" />
        Show status polls and withdrawals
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

function RowLinks({ event, filters }: { event: AuditEvent; filters: AuditFilters }) {
  const run = safeHttpUrl(event.trace_url);
  const product = callerProduct(event.caller);
  return (
    <p className="mt-3 flex flex-wrap gap-x-4 gap-y-1 text-xs">
      {filters.agent_id !== event.agent_id ? (
        <Link href={auditHref(withFilters(filters, { agent_id: event.agent_id }))} className={linkStyle}>
          Only this agent
        </Link>
      ) : null}
      {event.trace_id && filters.trace_id !== event.trace_id ? (
        <Link href={auditHref(withFilters(filters, { trace_id: event.trace_id }))} className={linkStyle}>
          Only this trace
        </Link>
      ) : null}
      {event.call_id && filters.call_id !== event.call_id ? (
        <Link href={auditHref({ view: "calls", call_id: event.call_id, system: true })} className={linkStyle}>
          This call&apos;s trail
        </Link>
      ) : null}
      {event.call_id ? (
        <Link href={approvalsHref("history", undefined, { call: event.call_id })} className={linkStyle}>
          Open in Approvals
        </Link>
      ) : null}
      {run ? (
        <a href={run} target="_blank" rel="noopener noreferrer" className={cn(linkStyle, "inline-flex items-center gap-1")}>
          Open run in {product ?? "the caller"}
          <ExternalLink className="size-3" aria-hidden="true" />
          <span className="sr-only">(opens in a new tab)</span>
        </a>
      ) : null}
    </p>
  );
}

function AuditRow({ event, agentName, filters }: { event: AuditEvent; agentName: string | undefined; filters: AuditFilters }) {
  const stages = orderedStages(event.stage_us);
  const more = suppressedLabel(event.suppressed_count);
  const repeats = repeatLabel(event.repeat_count, event.tool);
  const slowest = Math.max(1, ...stages.map(([, us]) => us));
  const caller = callerLabel(event.caller);
  return (
    <details className="group">
      <summary className="grid cursor-pointer list-none grid-cols-2 gap-x-3 gap-y-1 px-3 py-2.5 text-sm hover:bg-raised md:grid-cols-[9.5rem_minmax(0,1fr)_minmax(0,1fr)_10rem_5.5rem_5.5rem] md:items-center">
        <span className="font-mono text-xs text-muted">{formatTimestamp(event.created_at).replace(" UTC", "")}</span>
        <span className="min-w-0 truncate">
          <span className="text-fg">{agentName ?? shortId(event.agent_id)}</span>
          <span className="text-dim"> · </span>
          <span className="font-mono text-xs text-fg">{event.tool}</span>
        </span>
        <span className="min-w-0 truncate font-mono text-xs text-muted">{event.trace_id ?? "—"}</span>
        <span className="flex flex-wrap items-center gap-1">
          <AuditDecisionBadge decision={event.decision} error={event.error} />
          {/* ALLOWED means the gateway let the call through; the tool itself can
              still come back empty (NOT_FOUND). Say so in the row, not only in
              the expanded detail, so it never reads as a clean success. */}
          {event.decision === "ALLOWED" && event.error ? (
            <Tag className="font-mono text-warn">{/not found/i.test(event.error) ? "tool: not found" : "tool error"}</Tag>
          ) : null}
          {more ? (
            <span className="text-xs text-muted" title="Identical refusals in the same minute are counted into this row instead of getting rows of their own">
              {more}
            </span>
          ) : null}
          {repeats ? (
            <span className="text-xs text-muted" title={
                event.tool === "get_call_status"
                  ? "The agent asked for the same call's status again and got the same answer"
                  : "The agent repeated the same request and got the same answer"
              }>
              {repeats}
            </span>
          ) : null}
        </span>
        <span className="font-mono text-xs text-muted md:text-right">{formatMicros(event.total_us)}</span>
        <span className="font-mono text-xs text-muted md:text-right">{formatMicros(overheadMicros(event.stage_us))}</span>
      </summary>
      <div className="grid gap-5 border-t border-line bg-sunken px-3 py-4 md:grid-cols-2">
        <div className="min-w-0">
          <h4 className="text-xs font-medium text-fg">Decided at {event.stage}</h4>
          {event.actor ? (
            <p className="mt-1 text-xs text-muted">
              By {event.actor_name || (event.actor.startsWith("agent:") ? "the agent" : event.actor)}
            </p>
          ) : null}
          {event.reason || event.error ? (
            <p className="mt-1 text-xs text-muted">
              {event.reason}
              {event.error && event.error !== event.reason ? <span className="block font-mono text-2xs">{event.error}</span> : null}
            </p>
          ) : null}
          {stages.length > 0 ? (
            <table className="mt-3 w-full text-xs">
              <caption className="sr-only">Time per pipeline stage. The audit write itself is not included: a row can&apos;t time its own insert.</caption>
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
          ) : null}
          <RowLinks event={event} filters={filters} />
        </div>
        <div className="min-w-0">
          <h4 className="text-xs font-medium text-fg">Arguments (redacted)</h4>
          <pre className="mt-2 max-h-48 overflow-auto rounded-sm bg-surface p-2 font-mono text-2xs text-fg">
            {JSON.stringify(event.args ?? {}, null, 2)}
          </pre>
          <p className="mt-2 font-mono text-2xs text-muted">
            audit #{event.id} · agent {event.agent_id}
            {event.call_id ? ` · call ${event.call_id}` : ""}
            {caller ? ` · ${caller}` : ""}
          </p>
          {more ? (
            <p className="mt-1 text-2xs text-muted">
              This row is the first of its kind this minute; {event.suppressed_count.toLocaleString("en-US")} later identical
              refusals were counted here instead of logged one by one.
            </p>
          ) : null}
          {event.samples && event.samples.length > 0 ? (
            <div className="mt-3">
              <h5 className="text-xs font-medium text-fg">The {event.samples.length} most recent of them</h5>
              <ol className="mt-1 flex flex-col gap-1">
                {event.samples.map((sample) => (
                  <li key={`${sample.at}-${sample.args_sha256}`} className="rounded-sm bg-surface p-2 font-mono text-2xs text-muted">
                    <span className="text-fg">{formatTimestamp(sample.at).replace(" UTC", "")}</span>
                    {sample.trace_id ? (
                      <>
                        {" · "}
                        <Link href={auditHref(withFilters(filters, { trace_id: sample.trace_id }))} className={linkStyle}>
                          {sample.trace_id}
                        </Link>
                      </>
                    ) : null}
                    <span className="block truncate" title={`arguments sha256 ${sample.args_sha256}`}>
                      {sample.preview}
                    </span>
                  </li>
                ))}
              </ol>
            </div>
          ) : null}
        </div>
      </div>
    </details>
  );
}

async function AdminLog({ filters }: { filters: AuditFilters }) {
  const result = await listAdminEvents(filters);
  if (!result.ok) return <ApiProblem status={result.status} error={result.error} next={auditHref(filters)} />;
  const { events, next_cursor } = result.data;
  const filtered = isFiltered(filters);
  const select = cn(fieldStyles, "h-8 pr-6");
  return (
    <>
      <form method="get" action="/app/audit" className="flex flex-wrap items-end gap-2" aria-label="Filter admin changes">
        <input type="hidden" name="view" value="admin" />
        <label className="flex flex-col gap-1 text-xs text-muted">
          Area
          <select name="action" defaultValue={filters.action ?? ""} className={cn(select, "w-44")}>
            <option value="">Everything</option>
            {ACTION_GROUPS.map((g) => (
              <option key={g.value} value={g.value}>
                {g.label}
              </option>
            ))}
          </select>
        </label>
        <RangeFields filters={filters} />
        <label className="flex flex-col gap-1 text-xs text-muted">
          Who (user id)
          <Input name="actor" defaultValue={filters.actor ?? ""} className="w-44 font-mono text-xs" />
        </label>
        {filters.target_type ? <input type="hidden" name="target_type" value={filters.target_type} /> : null}
        {filters.target_id ? <input type="hidden" name="target_id" value={filters.target_id} /> : null}
        <Button type="submit" variant="primary">
          Apply
        </Button>
        <Link href="/app/audit?view=admin" className={buttonVariants({ variant: "ghost" })}>
          Clear
        </Link>
      </form>
      {events.length === 0 ? (
        <EmptyState
          icon={<ScrollText />}
          title={filtered ? "No changes match these filters" : "No admin changes yet"}
          description="Creating and revoking agents, grants, approval rules, notification channels and retention changes are recorded here, with who made them."
        />
      ) : (
        <>
          <div className="overflow-hidden rounded-md border border-line bg-surface">
            <div className="hidden grid-cols-[9.5rem_minmax(0,1fr)_minmax(0,1fr)_minmax(0,0.8fr)] gap-3 border-b border-line px-3 py-2 text-xs text-muted md:grid">
              <span>Time</span>
              <span>Change</span>
              <span>On</span>
              <span>By</span>
            </div>
            <ol className="divide-y divide-line" aria-label="Admin changes">
              {events.map((event) => (
                <li key={event.id}>
                  <AdminRow event={event} filters={filters} />
                </li>
              ))}
            </ol>
          </div>
          <Pager filters={filters} next={next_cursor} end="No older changes" />
        </>
      )}
    </>
  );
}

function AdminRow({ event, filters }: { event: AdminEvent; filters: AuditFilters }) {
  return (
    <details>
      <summary className="grid cursor-pointer list-none grid-cols-2 gap-x-3 gap-y-1 px-3 py-2.5 text-sm hover:bg-raised md:grid-cols-[9.5rem_minmax(0,1fr)_minmax(0,1fr)_minmax(0,0.8fr)] md:items-center">
        <span className="font-mono text-xs text-muted">{formatTimestamp(event.created_at).replace(" UTC", "")}</span>
        <span className="min-w-0 truncate text-fg">{actionLabel(event.action)}</span>
        <span className="min-w-0 truncate font-mono text-xs text-muted">
          {event.target_type}
          {event.target_id ? ` ${shortId(event.target_id)}` : ""}
        </span>
        <span className="min-w-0 truncate text-xs text-muted">{event.actor_name || event.actor}</span>
      </summary>
      <div className="border-t border-line bg-sunken px-3 py-4">
        <pre className="max-h-48 overflow-auto rounded-sm bg-surface p-2 font-mono text-2xs text-fg">
          {JSON.stringify(event.detail ?? {}, null, 2)}
        </pre>
        <p className="mt-2 flex flex-wrap gap-x-4 font-mono text-2xs text-muted">
          <span>
            {event.action} · #{event.id} · by {event.actor}
          </span>
          {event.target_id && filters.target_id !== event.target_id ? (
            <Link
              href={auditHref({ view: "admin", target_type: event.target_type, target_id: event.target_id })}
              className={cn(linkStyle, "font-sans text-xs")}
            >
              Every change to this {event.target_type}
            </Link>
          ) : null}
          {event.target_type === "agent" && event.target_id ? (
            <Link href={auditHref({ view: "calls", agent_id: event.target_id })} className={cn(linkStyle, "font-sans text-xs")}>
              This agent&apos;s calls
            </Link>
          ) : null}
        </p>
      </div>
    </details>
  );
}
