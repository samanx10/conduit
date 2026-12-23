import { ArrowRight, Check, Circle } from "lucide-react";
import Link from "next/link";
import { Suspense } from "react";

import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { LiveRefresh } from "@/components/app/LiveRefresh";
import { PageHeader, Section, StatStrip } from "@/components/app/PageParts";
import { DecisionBadge } from "@/components/app/StatusBadge";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { isDecision } from "@/lib/decisions";
import { formatCount, formatTimestamp } from "@/lib/format";
import { getOverview } from "@/lib/workspace";
import { decisionTiles, type Overview, progressLabel, setupSteps } from "@/lib/workspace-format";
import { cn } from "@/lib/utils";

/**
 * /app: what's set up, what's happening, and what to do next (audit CUX-21,
 * CUX-27). Every number is counted by the gateway from live data
 * (GET /v1/workspace/overview); nothing is stored for this page.
 */
export function OverviewPage({ user }: { user: WorkspaceUser }) {
  return (
    <>
      <PageHeader
        eyebrow={user.isDemo ? "Demo workspace. Read-only sample data." : "Workspace"}
        title={user.workspaceName ?? "Your workspace"}
        description="Your documents, the agents that use them, and every call they make through Conduit."
      />
      <Suspense fallback={<Skeleton className="h-64 w-full" />}>
        <OverviewBody isDemo={user.isDemo} />
      </Suspense>
    </>
  );
}

async function OverviewBody({ isDemo }: { isDemo: boolean }) {
  const result = await getOverview();
  if (!result.ok) {
    return <ApiProblem status={result.status} error={result.error} code={result.code} requestId={result.requestId} next="/app" />;
  }
  const o = result.data;
  const steps = setupSteps(o);
  const allDone = steps.every((s) => s.done);
  // Waiting for something that arrives on its own: an ingest finishing, the
  // first call from a client being connected, a held call to decide.
  const waiting = !allDone && (o.documents.processing > 0 || o.first_call_at === null || o.pending_approvals > 0);
  return (
    <>
      <LiveRefresh active={waiting} />
      {!allDone && !isDemo ? <SetupChecklist steps={steps} /> : null}
      <Section title="Last 24 hours" description="Calls agents made through the gateway, by what the gateway decided.">
        <div className="flex flex-col gap-6">
          <StatStrip
            stats={[
              { label: "Active agents", value: formatCount(o.agents.active), hint: `${formatCount(o.agents.called_24h)} called today` },
              ...decisionTiles(o.calls_24h).map((t) => ({ label: t.label, value: formatCount(t.count) })),
            ]}
          />
          {o.pending_approvals > 0 ? (
            <div>
              <Button asChild size="sm" variant="primary">
                <Link href="/app/approvals">
                  Review {formatCount(o.pending_approvals)} held {o.pending_approvals === 1 ? "call" : "calls"}
                  <ArrowRight />
                </Link>
              </Button>
            </div>
          ) : null}
        </div>
      </Section>
      <Section title="Latest calls" description="The five most recent entries in the audit log.">
        <RecentCalls recent={o.recent} />
      </Section>
      <Section title="Documents" description="What agents can search. Documents are split into passages when they're processed.">
        <StatStrip
          stats={[
            { label: "Documents", value: formatCount(o.documents.total) },
            { label: "Ready", value: formatCount(o.documents.ready) },
            { label: "Processing", value: formatCount(o.documents.processing) },
            { label: "Failed", value: formatCount(o.documents.failed) },
          ]}
        />
        <div className="mt-6">
          <Button asChild size="sm">
            <Link href="/app/documents">
              View documents
              <ArrowRight />
            </Link>
          </Button>
        </div>
      </Section>
    </>
  );
}

function SetupChecklist({ steps }: { steps: ReturnType<typeof setupSteps> }) {
  const next = steps.find((s) => !s.done);
  return (
    <Section title="Get set up" description={progressLabel(steps)}>
      <ol className="flex flex-col divide-y divide-line border-y border-line" aria-label="Setup steps">
        {steps.map((step) => {
          const current = step.id === next?.id;
          return (
            <li key={step.id} className="flex flex-wrap items-start gap-3 py-3">
              <span
                aria-hidden="true"
                className={cn(
                  "mt-0.5 grid size-5 shrink-0 place-items-center rounded-full border",
                  step.done ? "border-fg bg-fg text-bg" : current ? "border-accent text-accent" : "border-line-strong text-dim",
                )}
              >
                {step.done ? <Check className="size-3" /> : <Circle className="size-2 fill-current" />}
              </span>
              <div className="min-w-0 flex-1">
                <p className={cn("text-sm", step.done ? "text-muted" : "text-fg")}>
                  {step.title}
                  <span className="sr-only">{step.done ? " (done)" : " (to do)"}</span>
                </p>
                <p className="text-xs text-muted">{step.detail}</p>
              </div>
              {!step.done ? (
                <Button asChild size="sm" variant={current ? "primary" : "ghost"}>
                  <Link href={step.href}>
                    {step.action}
                    <ArrowRight />
                  </Link>
                </Button>
              ) : null}
            </li>
          );
        })}
      </ol>
    </Section>
  );
}

function RecentCalls({ recent }: { recent: Overview["recent"] }) {
  if (recent.length === 0) {
    return <p className="text-sm text-muted">No calls yet. When an agent calls a tool, it shows up here and in the audit log.</p>;
  }
  return (
    <div className="flex flex-col gap-4">
      <ul className="flex flex-col divide-y divide-line border-y border-line">
        {recent.map((r) => (
          <li key={r.id} className="flex flex-wrap items-center gap-x-3 gap-y-1 py-2 text-13">
            {isDecision(r.decision) ? <DecisionBadge decision={r.decision} /> : <span className="font-mono text-2xs text-muted">{r.decision}</span>}
            <span className="font-mono text-fg">{r.tool}</span>
            <span className="text-muted">by {r.agent_name ?? "a deleted agent"}</span>
            <span className="ml-auto font-mono text-xs text-muted">{formatTimestamp(r.created_at)}</span>
          </li>
        ))}
      </ul>
      <div>
        <Button asChild size="sm">
          <Link href="/app/audit">
            Open the audit log
            <ArrowRight />
          </Link>
        </Button>
      </div>
    </div>
  );
}
