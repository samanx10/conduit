import { DecisionBadge } from "@/components/app/StatusBadge";
import { type HeldCallStatus, statusLabel } from "@/lib/approvals-format";
import { isDecision } from "@/lib/decisions";
import { cn } from "@/lib/utils";

const BASE =
  "inline-flex h-5 items-center rounded-xs px-1.5 font-mono text-2xs font-medium tracking-wide whitespace-nowrap uppercase";

/**
 * A held call's status, in the decision badge's style. Approve and reject keep
 * green and red; the lifecycle's own endings (expired, withdrawn) are neutral,
 * a run in progress or with an unknown outcome is amber, because it needs a
 * person's attention, not because it was allowed or denied.
 */
export function OutcomeBadge({ status, className }: { status: HeldCallStatus; className?: string }) {
  if (status === "approved") return <DecisionBadge decision="APPROVED" className={className} />;
  if (status === "rejected") return <DecisionBadge decision="REJECTED" className={className} />;
  if (status === "pending") return <DecisionBadge decision="PENDING_APPROVAL" className={className} />;
  const tone =
    status === "execution_unknown" || status === "executing"
      ? "border border-accent-line bg-accent-soft text-accent"
      : "border border-line-strong text-muted";
  return <span className={cn(BASE, tone, className)}>{statusLabel(status)}</span>;
}

/** An audit row's decision, including the lifecycle's EXPIRED, WITHDRAWN and ERROR. */
export function AuditDecisionBadge({ decision, error }: { decision: string; error?: string | null }) {
  if (isDecision(decision)) return <DecisionBadge decision={decision} />;
  if (decision === "ERROR" && error === "EXECUTION_UNKNOWN") {
    return <span className={cn(BASE, "border border-accent-line bg-accent-soft text-accent")}>OUTCOME UNKNOWN</span>;
  }
  return <span className={cn(BASE, "border border-line-strong text-muted")}>{decision}</span>;
}
