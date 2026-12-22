import { History, ShieldCheck } from "lucide-react";
import Link from "next/link";
import { type ReactNode, Suspense } from "react";

import { decideHeldCall } from "@/app/app/approval-actions";
import { ApprovalsTabs } from "@/components/app/ApprovalsTabs";
import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { EmptyState, PageHeader } from "@/components/app/PageParts";
import { ReviewControls } from "@/components/app/ReviewControls";
import { DecisionBadge, Tag } from "@/components/app/StatusBadge";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { buttonVariants } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import {
  type ApprovalsView,
  approvalsHref,
  executionSummary,
  expiresIn,
  parseApprovalsParams,
  prettyArgs,
} from "@/lib/approvals-format";
import { type HeldCall, listApprovals } from "@/lib/approvals";
import { formatTimestamp } from "@/lib/format";
import { cn } from "@/lib/utils";

type SearchParams = Promise<Record<string, string | string[] | undefined>>;

/**
 * High-risk calls held at the risk gate (stage 6). The inbox shows exactly what will run;
 * approving runs it once, now, with those arguments. History shows what each decision did.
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
        <Approvals searchParams={searchParams} />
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

async function Approvals({ searchParams }: { searchParams: SearchParams }) {
  const { view, cursor } = parseApprovalsParams(await searchParams);
  const result = await listApprovals(view, cursor);
  if (!result.ok) {
    return (
      <div className="flex flex-col gap-4">
        <ApprovalsTabs view={view} pending={null} />
        <ApiProblem status={result.status} error={result.error} next={approvalsHref(view)} />
      </div>
    );
  }
  const { approvals, next_cursor, pending_count } = result.data;
  return (
    <div className="flex flex-col gap-5">
      <ApprovalsTabs view={view} pending={pending_count} />
      {approvals.length === 0 ? (
        <NothingHere view={view} paged={Boolean(cursor)} />
      ) : view === "pending" ? (
        <ol className="flex flex-col gap-4" aria-label="Calls waiting for a decision">
          {approvals.map((call) => (
            <li key={call.call_id}>
              <PendingCard call={call} />
            </li>
          ))}
        </ol>
      ) : (
        <HistoryList calls={approvals} />
      )}
      {cursor || next_cursor ? (
        <nav aria-label="Approval pages" className="flex items-center justify-between gap-2 text-sm">
          {cursor ? (
            <Link href={approvalsHref(view)} className="text-accent underline-offset-4 hover:underline">
              Newest
            </Link>
          ) : (
            <span />
          )}
          {next_cursor ? (
            <Link href={approvalsHref(view, next_cursor)} className={buttonVariants({ variant: "secondary", size: "sm" })}>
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

function NothingHere({ view, paged }: { view: ApprovalsView; paged: boolean }) {
  if (view === "pending") {
    return (
      <EmptyState
        icon={<ShieldCheck />}
        title="Nothing is waiting"
        description="When an agent calls a high-risk tool such as reset_password, the call stops at the risk gate and appears here with its exact arguments."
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
      description="Approved, rejected and expired calls are kept here with who decided and what the call returned."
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

function PendingCard({ call }: { call: HeldCall }) {
  return (
    <article className="rounded-lg border border-line bg-surface" aria-labelledby={`call-${call.call_id}`}>
      <header className="flex flex-wrap items-center justify-between gap-3 border-b border-line px-4 py-3">
        <h3 id={`call-${call.call_id}`} className="min-w-0 text-sm text-fg">
          <span className="font-mono">{call.tool}</span>
          <span className="text-dim"> · </span>
          <span>{call.agent_name ?? call.agent_id.slice(0, 8)}</span>
        </h3>
        <DecisionBadge decision="PENDING_APPROVAL" />
      </header>
      <div className="grid gap-4 px-4 py-4 md:grid-cols-[minmax(0,1fr)_14rem]">
        <div className="min-w-0">
          <h4 className="text-xs text-muted">Arguments that will run</h4>
          <pre className="mt-1.5 max-h-64 overflow-auto rounded-sm bg-sunken p-3 font-mono text-xs text-fg">{prettyArgs(call.args)}</pre>
        </div>
        <dl className="grid grid-cols-2 content-start gap-3 md:grid-cols-1">
          <Meta label="Requested" mono={false}>
            {formatTimestamp(call.requested_at)}
          </Meta>
          <Meta label="Expires" mono={false}>
            <time dateTime={call.expires_at} title={formatTimestamp(call.expires_at)}>
              {expiresIn(call.expires_at)}
            </time>
          </Meta>
          <Meta label="Trace">{call.trace_id ?? "—"}</Meta>
          <Meta label="Call id">{call.call_id}</Meta>
        </dl>
      </div>
      <footer className="border-t border-line bg-sunken px-4 pb-4">
        <ReviewControls action={decideHeldCall} callId={call.call_id} />
      </footer>
    </article>
  );
}

function Outcome({ call }: { call: HeldCall }) {
  if (call.status === "approved") return <DecisionBadge decision="APPROVED" />;
  if (call.status === "rejected") return <DecisionBadge decision="REJECTED" />;
  return <Tag className="font-mono text-2xs uppercase">Expired</Tag>;
}

function HistoryList({ calls }: { calls: HeldCall[] }) {
  return (
    <div className="overflow-hidden rounded-md border border-line bg-surface">
      <div className="hidden grid-cols-[9.5rem_minmax(0,1fr)_8.5rem_minmax(0,0.8fr)] gap-3 border-b border-line px-3 py-2 text-xs text-muted md:grid">
        <span>Decided</span>
        <span>Agent · tool</span>
        <span>Outcome</span>
        <span>By</span>
      </div>
      <ol className="divide-y divide-line" aria-label="Decided calls">
        {calls.map((call) => (
          <li key={call.call_id}>
            <details>
              <summary className="grid cursor-pointer list-none grid-cols-2 gap-x-3 gap-y-1 px-3 py-2.5 text-sm hover:bg-raised md:grid-cols-[9.5rem_minmax(0,1fr)_8.5rem_minmax(0,0.8fr)] md:items-center">
                <span className="font-mono text-xs text-muted">{formatTimestamp(call.decided_at ?? call.requested_at).replace(" UTC", "")}</span>
                <span className="min-w-0 truncate">
                  <span className="text-fg">{call.agent_name ?? call.agent_id.slice(0, 8)}</span>
                  <span className="text-dim"> · </span>
                  <span className="font-mono text-xs text-fg">{call.tool}</span>
                </span>
                <span>
                  <Outcome call={call} />
                </span>
                <span className="min-w-0 truncate font-mono text-xs text-muted">{call.decided_by ?? "expired unanswered"}</span>
              </summary>
              <div className="grid gap-5 border-t border-line bg-sunken px-3 py-4 md:grid-cols-2">
                <div className="min-w-0">
                  <h4 className="text-xs font-medium text-fg">Arguments</h4>
                  <pre className="mt-2 max-h-48 overflow-auto rounded-sm bg-surface p-2 font-mono text-2xs text-fg">{prettyArgs(call.args)}</pre>
                  <p className="mt-2 font-mono text-2xs text-muted">
                    call {call.call_id}
                    {call.trace_id ? ` · trace ${call.trace_id}` : ""}
                  </p>
                </div>
                <div className="min-w-0">
                  <h4 className="text-xs font-medium text-fg">What happened</h4>
                  <p className="mt-1 text-xs text-muted">{executionSummary(call)}</p>
                  {call.reason ? <p className="mt-1 text-xs text-muted">Reason: {call.reason}</p> : null}
                  {call.executed_at ? (
                    <>
                      <p className="mt-2 font-mono text-2xs text-muted">executed {formatTimestamp(call.executed_at)}</p>
                      <pre className="mt-1 max-h-48 overflow-auto rounded-sm bg-surface p-2 font-mono text-2xs text-fg">
                        {call.error ? call.error : prettyArgs(call.result)}
                      </pre>
                    </>
                  ) : null}
                </div>
              </div>
            </details>
          </li>
        ))}
      </ol>
    </div>
  );
}
