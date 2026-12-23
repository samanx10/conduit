import { ExternalLink, History, ShieldCheck } from "lucide-react";
import Link from "next/link";
import { type ReactNode, Suspense } from "react";

import { ApprovalsTabs } from "@/components/app/ApprovalsTabs";
import { DemoLock } from "@/components/app/DemoLock";
import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { Countdown } from "@/components/app/oversight/Countdown";
import { InboxKeyboard } from "@/components/app/oversight/InboxKeyboard";
import { InboxRefresher } from "@/components/app/oversight/InboxRefresher";
import { InboxSelection, SelectCall } from "@/components/app/oversight/InboxSelection";
import { OutcomeBadge } from "@/components/app/oversight/OutcomeBadge";
import { PolicyEditor } from "@/components/app/oversight/PolicyEditor";
import { RerequestButton } from "@/components/app/oversight/RerequestButton";
import { RevokeAgentButton } from "@/components/app/oversight/RevokeAgentButton";
import { EmptyState, PageHeader } from "@/components/app/PageParts";
import { ReviewControls } from "@/components/app/ReviewControls";
import { Tag } from "@/components/app/StatusBadge";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { Button, buttonVariants } from "@/components/ui/button";
import { fieldStyles } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { getApproval, type HeldCall, listApprovals } from "@/lib/approvals";
import {
  type ApprovalsFilters,
  type ApprovalsView,
  approvalsHref,
  auditTrailHref,
  callerLabel,
  callerProduct,
  deciderLabel,
  effectLine,
  executionSummary,
  expiresIn,
  isSystemTool,
  parseApprovalsParams,
  prettyArgs,
  safeHttpUrl,
  selfApprovalNote,
} from "@/lib/approvals-format";
import { formatTimestamp } from "@/lib/format";
import { type AgentRow, listAgents, listTools } from "@/lib/governance";
import { roleAtLeast } from "@/lib/workspace-role";
import { cn } from "@/lib/utils";

type SearchParams = Promise<Record<string, string | string[] | undefined>>;

/**
 * High-risk calls held at the risk gate (stage 6). The inbox shows exactly what will run;
 * approving runs it once, now, with those arguments. History shows what each decision did,
 * and Rules changes which calls are held.
 */
export function ApprovalsPage({ user, searchParams }: { user: WorkspaceUser; searchParams: SearchParams }) {
  return (
    <>
      <PageHeader
        eyebrow={user.workspaceName}
        title="Approvals"
        description="High-risk tool calls stop at the risk gate and wait here. Approving runs the call once, with exactly the arguments shown; the agent reads the outcome with get_call_status."
      />
      <Suspense fallback={<ApprovalsSkeleton />}>
        <Approvals user={user} searchParams={searchParams} />
      </Suspense>
    </>
  );
}

function ApprovalsSkeleton() {
  return (
    <div className="flex flex-col gap-4" aria-busy="true">
      <Skeleton className="h-9 w-full" />
      <Skeleton className="h-56 w-full" />
      <Skeleton className="h-56 w-full" />
    </div>
  );
}

async function Approvals({ user, searchParams }: { user: WorkspaceUser; searchParams: SearchParams }) {
  const { view, cursor, ...filters } = parseApprovalsParams(await searchParams);
  if (view === "rules") {
    return (
      <div className="flex flex-col gap-5">
        <ApprovalsTabs view={view} pending={null} />
        <PolicyEditor />
      </div>
    );
  }
  if (filters.call) return <OneCall view={view} id={filters.call} me={user.id} />;

  const [result, agents, tools] = await Promise.all([listApprovals(view, cursor, filters), listAgents(), listTools()]);
  if (!result.ok) {
    return (
      <div className="flex flex-col gap-4">
        <ApprovalsTabs view={view} pending={null} />
        <ApiProblem status={result.status} error={result.error} next={approvalsHref(view)} />
      </div>
    );
  }
  const { approvals, next_cursor, pending_count } = result.data;
  const agentList = agents.ok ? agents.data.agents : [];
  const toolNames = tools.ok ? tools.data.tools.map((t) => t.name).filter((t) => !isSystemTool(t)) : [];
  const filtered = Boolean(filters.agent_id || filters.tool);
  const canDecide = roleAtLeast(user.workspaceRole, "admin") && !user.isDemo;

  return (
    <div className="flex flex-col gap-5">
      <ApprovalsTabs view={view} pending={pending_count} />
      <Filters view={view} filters={filters} agents={agentList} tools={toolNames} />
      {view === "pending" && !cursor ? (
        <InboxRefresher count={filtered ? approvals.length : pending_count} newestId={filtered ? null : (approvals[0]?.call_id ?? null)} />
      ) : null}
      {approvals.length === 0 ? (
        <NothingHere view={view} paged={Boolean(cursor)} filtered={filtered} />
      ) : view === "pending" ? (
        <>
          <InboxKeyboard />
          <InboxSelection ids={approvals.map((c) => c.call_id)} canDecide={canDecide}>
            <ol className="flex flex-col gap-4" aria-label="Calls waiting for a decision">
              {approvals.map((call) => (
                <li key={call.call_id}>
                  <PendingCard call={call} selectable={canDecide && approvals.length > 1} />
                </li>
              ))}
            </ol>
          </InboxSelection>
        </>
      ) : (
        <HistoryList calls={approvals} me={user.id} />
      )}
      {cursor || next_cursor ? (
        <nav aria-label="Approval pages" className="flex items-center justify-between gap-2 text-sm">
          {cursor ? (
            <Link href={approvalsHref(view, undefined, filters)} className="text-accent underline-offset-4 hover:underline">
              Newest
            </Link>
          ) : (
            <span />
          )}
          {next_cursor ? (
            <Link href={approvalsHref(view, next_cursor, filters)} className={buttonVariants({ variant: "secondary", size: "sm" })}>
              Older calls
            </Link>
          ) : (
            <span className="text-xs text-muted">No older calls</span>
          )}
        </nav>
      ) : null}
    </div>
  );
}

/** A deep link (`?call=`, from a notification or a toast): that one call, wherever it now is. */
async function OneCall({ view, id, me }: { view: ApprovalsView; id: string; me: string }) {
  const result = await getApproval(id);
  const back = (
    <Link href={approvalsHref(view)} className="text-sm text-accent underline-offset-4 hover:underline">
      Show every call
    </Link>
  );
  if (!result.ok) {
    return (
      <div className="flex flex-col gap-4">
        <ApprovalsTabs view={view} pending={null} />
        {result.status === 404 ? (
          <EmptyState icon={<History />} title="No such call" description="It may belong to another workspace, or the link is incomplete." action={back} />
        ) : (
          <ApiProblem status={result.status} error={result.error} next={approvalsHref(view, undefined, { call: id })} />
        )}
      </div>
    );
  }
  const call = result.data;
  const pending = call.status === "pending";
  return (
    <div className="flex flex-col gap-5">
      <ApprovalsTabs view={pending ? "pending" : "history"} pending={null} />
      <div className="flex items-center justify-between gap-3">
        <p className="text-sm text-muted">{pending ? "This call is waiting for a decision." : "This call has been decided."}</p>
        {back}
      </div>
      {pending ? <PendingCard call={call} selectable={false} /> : <HistoryList calls={[call]} me={me} open />}
    </div>
  );
}

function Filters({
  view,
  filters,
  agents,
  tools,
}: {
  view: ApprovalsView;
  filters: ApprovalsFilters;
  agents: AgentRow[];
  tools: string[];
}) {
  const select = cn(fieldStyles, "h-8 pr-6");
  return (
    <form method="get" action="/app/approvals" className="flex flex-wrap items-end gap-2" aria-label="Filter calls">
      {view === "history" ? <input type="hidden" name="view" value="history" /> : null}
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
      <Button type="submit" size="md">
        Apply
      </Button>
      {filters.agent_id || filters.tool ? (
        <Link href={approvalsHref(view)} className={buttonVariants({ variant: "ghost" })}>
          Clear
        </Link>
      ) : null}
    </form>
  );
}

function NothingHere({ view, paged, filtered }: { view: ApprovalsView; paged: boolean; filtered: boolean }) {
  if (filtered) {
    return (
      <EmptyState
        icon={<History />}
        title="No calls match these filters"
        description="Clear the filters to see every call."
        action={
          <Link href={approvalsHref(view)} className={buttonVariants({ variant: "secondary" })}>
            Clear filters
          </Link>
        }
      />
    );
  }
  if (view === "pending") {
    return (
      <EmptyState
        icon={<ShieldCheck />}
        title="Nothing is waiting"
        description="When an agent calls a high-risk tool such as reset_password, the call stops at the risk gate and appears here with its exact arguments. This page checks for new calls every 15 seconds."
        action={
          paged ? (
            <Link href={approvalsHref("pending")} className={buttonVariants({ variant: "secondary" })}>
              Back to the newest
            </Link>
          ) : undefined
        }
      />
    );
  }
  return (
    <EmptyState
      icon={<History />}
      title="No decisions yet"
      description="Approved, rejected, expired and withdrawn calls are kept here with who decided and what the call returned."
    />
  );
}

function Meta({ label, children, mono = true }: { label: string; children: ReactNode; mono?: boolean }) {
  return (
    <div className="min-w-0">
      <dt className="text-xs text-muted">{label}</dt>
      <dd className={cn("mt-0.5 truncate text-13 text-fg", mono && "font-mono text-xs")}>{children}</dd>
    </div>
  );
}

/** "Open run in Tracebase" when the caller sent a run link, with who asked. */
function CallerLinks({ call }: { call: HeldCall }) {
  const run = safeHttpUrl(call.trace_url);
  const product = callerProduct(call.caller);
  return (
    <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs">
      {run ? (
        <a href={run} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 text-accent underline-offset-4 hover:underline">
          Open run in {product ?? "the caller"}
          <ExternalLink className="size-3" aria-hidden="true" />
          <span className="sr-only">(opens in a new tab)</span>
        </a>
      ) : null}
      <Link href={auditTrailHref(call.call_id)} className="text-accent underline-offset-4 hover:underline">
        Audit trail
      </Link>
    </div>
  );
}

function PendingCard({ call, selectable }: { call: HeldCall; selectable: boolean }) {
  const agent = call.agent_name ?? call.agent_id.slice(0, 8);
  const caller = callerLabel(call.caller);
  return (
    <article
      data-inbox-card
      tabIndex={-1}
      className="rounded-lg border border-line bg-surface outline-hidden focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
      aria-labelledby={`call-${call.call_id}`}
    >
      <header className="flex flex-wrap items-center justify-between gap-3 border-b border-line px-4 py-3">
        <div className="flex min-w-0 items-center gap-3">
          {selectable ? <SelectCall id={call.call_id} label={`${call.tool} from ${agent}`} /> : null}
          <h2 id={`call-${call.call_id}`} className="min-w-0 text-sm text-fg">
            <span className="font-mono">{call.tool}</span>
            <span className="text-dim"> · </span>
            <span>{agent}</span>
          </h2>
          {call.tool_risk === "high" ? <Tag className="font-mono text-2xs">high risk</Tag> : null}
        </div>
        <span className="flex items-center gap-3 text-xs text-muted">
          <Countdown expiresAt={call.expires_at} initial={expiresIn(call.expires_at)} />
          <OutcomeBadge status="pending" />
        </span>
      </header>
      <div className="grid gap-4 px-4 py-4 md:grid-cols-[minmax(0,1fr)_14rem]">
        <div className="min-w-0">
          <p className="text-sm text-fg">{effectLine(call)}</p>
          {call.tool_description ? <p className="mt-1 text-xs text-muted">{call.tool_description}</p> : null}
          <h3 className="mt-4 text-xs text-muted">Arguments that will run</h3>
          <pre className="mt-1.5 max-h-64 overflow-auto rounded-sm bg-sunken p-3 font-mono text-xs text-fg">{prettyArgs(call.args)}</pre>
          {call.retry_of ? (
            <p className="mt-2 text-xs text-muted">
              A re-request of{" "}
              <Link href={approvalsHref("history", undefined, { call: call.retry_of })} className="font-mono text-accent underline-offset-4 hover:underline">
                {call.retry_of.slice(0, 8)}
              </Link>
              , whose outcome was unknown. Check the target system before approving.
            </p>
          ) : null}
        </div>
        <dl className="grid grid-cols-2 content-start gap-3 md:grid-cols-1">
          <Meta label="Requested" mono={false}>
            {formatTimestamp(call.requested_at)}
          </Meta>
          <Meta label="Expires" mono={false}>
            {formatTimestamp(call.expires_at)}
          </Meta>
          {caller ? <Meta label="Asked by">{caller}</Meta> : null}
          <Meta label="Trace">{call.trace_id ?? "—"}</Meta>
          <Meta label="Call id">{call.call_id}</Meta>
        </dl>
      </div>
      <footer className="flex flex-col gap-3 border-t border-line bg-sunken px-4 pb-4">
        <DemoLock min="admin" className="mt-4">
          <ReviewControls callId={call.call_id} approveBlocked={selfApprovalNote(call)} />
        </DemoLock>
        <div className="flex flex-wrap items-center justify-between gap-3">
          <CallerLinks call={call} />
          <DemoLock min="admin" hint={false}>
            <RevokeAgentButton agentId={call.agent_id} agentName={agent} />
          </DemoLock>
        </div>
      </footer>
    </article>
  );
}

function HistoryList({ calls, me, open = false }: { calls: HeldCall[]; me: string; open?: boolean }) {
  return (
    <div className="overflow-hidden rounded-md border border-line bg-surface">
      <div className="hidden grid-cols-[9.5rem_minmax(0,1fr)_9.5rem_minmax(0,0.8fr)] gap-3 border-b border-line px-3 py-2 text-xs text-muted md:grid">
        <span>Decided</span>
        <span>Agent · tool</span>
        <span>Outcome</span>
        <span>By</span>
      </div>
      <ol className="divide-y divide-line" aria-label="Decided calls">
        {calls.map((call) => (
          <li key={call.call_id}>
            <HistoryRow call={call} me={me} open={open} />
          </li>
        ))}
      </ol>
    </div>
  );
}

function decidedBy(call: HeldCall, me: string): string {
  if (call.status === "withdrawn") return "the agent";
  if (call.status === "expired") return "expired unanswered";
  return deciderLabel(call, me) ?? "—";
}

function HistoryRow({ call, me, open }: { call: HeldCall; me: string; open: boolean }) {
  const caller = callerLabel(call.caller);
  return (
    <details open={open}>
      <summary className="grid cursor-pointer list-none grid-cols-2 gap-x-3 gap-y-1 px-3 py-2.5 text-sm hover:bg-raised md:grid-cols-[9.5rem_minmax(0,1fr)_9.5rem_minmax(0,0.8fr)] md:items-center">
        <span className="font-mono text-xs text-muted">{formatTimestamp(call.decided_at ?? call.requested_at).replace(" UTC", "")}</span>
        <span className="min-w-0 truncate">
          <span className="text-fg">{call.agent_name ?? call.agent_id.slice(0, 8)}</span>
          <span className="text-dim"> · </span>
          <span className="font-mono text-xs text-fg">{call.tool}</span>
        </span>
        <span>
          <OutcomeBadge status={call.status} />
        </span>
        <span className="min-w-0 truncate text-xs text-muted" title={call.decided_by_email ?? undefined}>
          {decidedBy(call, me)}
        </span>
      </summary>
      <div className="grid gap-5 border-t border-line bg-sunken px-3 py-4 md:grid-cols-2">
        <div className="min-w-0">
          <p className="text-xs font-medium text-fg">Arguments</p>
          <pre className="mt-2 max-h-48 overflow-auto rounded-sm bg-surface p-2 font-mono text-2xs text-fg">{prettyArgs(call.args)}</pre>
          <p className="mt-2 font-mono text-2xs text-muted">
            call {call.call_id}
            {call.trace_id ? ` · trace ${call.trace_id}` : ""}
            {caller ? ` · ${caller}` : ""}
          </p>
          <div className="mt-2">
            <CallerLinks call={call} />
          </div>
        </div>
        <div className="min-w-0">
          <p className="text-xs font-medium text-fg">What happened</p>
          <p className={cn("mt-1 text-xs", call.status === "execution_unknown" ? "text-accent" : "text-muted")}>{executionSummary(call)}</p>
          {call.reason ? <p className="mt-1 text-xs text-muted">Reason: {call.reason}</p> : null}
          {call.decided_by_email && call.decided_by !== me ? (
            <p className="mt-1 text-xs text-muted">Decided by {call.decided_by_email}</p>
          ) : null}
          {call.executed_at ? (
            <>
              <p className="mt-2 font-mono text-2xs text-muted">executed {formatTimestamp(call.executed_at)}</p>
              <pre className="mt-1 max-h-48 overflow-auto rounded-sm bg-surface p-2 font-mono text-2xs text-fg">
                {call.error ? call.error : prettyArgs(call.result)}
              </pre>
            </>
          ) : null}
          {call.status === "execution_unknown" ? (
            <div className="mt-3 flex flex-col gap-2">
              {call.retried_as ? (
                <p className="text-xs text-muted">
                  Re-requested as{" "}
                  <Link href={approvalsHref("pending", undefined, { call: call.retried_as })} className="font-mono text-accent underline-offset-4 hover:underline">
                    {call.retried_as.slice(0, 8)}
                  </Link>
                  .
                </p>
              ) : (
                <DemoLock min="admin">
                  <RerequestButton callId={call.call_id} />
                </DemoLock>
              )}
            </div>
          ) : null}
        </div>
      </div>
    </details>
  );
}
