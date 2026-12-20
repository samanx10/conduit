import { Badge } from "@/components/ui/badge";
import type { Decision, DocumentStatus, IngestJobStatus } from "@/lib/decisions";
import { cn } from "@/lib/utils";

/**
 * Status, decision and tag are three different things:
 * - StatusDot: a 6px dot and a sentence-case label, for work in progress (documents, ingest jobs).
 * - DecisionBadge: a tool call's outcome. Mono, uppercase, 11px (DESIGN.md "Status labels").
 * - Tag (ui/badge): neutral facts such as a tool name or `seeded`.
 * Green and red mean allow and deny, nothing else; amber is the held state.
 */
type Dot = "queued" | "running" | "pass" | "fail" | "held";

const DOT: Record<Dot, string> = {
  queued: "border border-faint",
  running: "bg-accent animate-[pulse_1.2s_ease-in-out_infinite]",
  pass: "bg-pass",
  fail: "bg-fail",
  held: "bg-warn",
};

export function StatusDot({ dot, label, className }: { dot: Dot; label: string; className?: string }) {
  return (
    <span className={cn("inline-flex items-center gap-1.5 text-13 whitespace-nowrap text-muted", className)}>
      <span aria-hidden="true" className={cn("size-1.5 shrink-0 rounded-full", DOT[dot])} />
      {label}
    </span>
  );
}

const DOCUMENT: Record<DocumentStatus, [Dot, string]> = {
  pending: ["queued", "Pending"],
  ingesting: ["running", "Ingesting"],
  ready: ["pass", "Ready"],
  failed: ["fail", "Failed"],
};

export function DocumentStatusDot({ status, className }: { status: DocumentStatus; className?: string }) {
  const [dot, label] = DOCUMENT[status];
  return <StatusDot dot={dot} label={label} className={className} />;
}

const JOB: Record<IngestJobStatus, [Dot, string]> = {
  queued: ["queued", "Queued"],
  running: ["running", "Running"],
  done: ["pass", "Done"],
  failed: ["fail", "Failed"],
};

export function IngestJobStatusDot({ status, className }: { status: IngestJobStatus; className?: string }) {
  const [dot, label] = JOB[status];
  return <StatusDot dot={dot} label={label} className={className} />;
}

// RATE_LIMITED and INVALID_ARGS are neutral: the call was refused for a reason
// that is not a policy decision (too fast, malformed), so they must not read as
// a deny (red) or an allow (green). They get the hairline outline instead.
const DECISION: Record<Decision, { label: string; tone: string }> = {
  ALLOWED: { label: "ALLOWED", tone: "bg-pass-soft text-pass" },
  APPROVED: { label: "APPROVED", tone: "bg-pass-soft text-pass" },
  DENIED: { label: "DENIED", tone: "bg-fail-soft text-fail" },
  REJECTED: { label: "REJECTED", tone: "bg-fail-soft text-fail" },
  PENDING_APPROVAL: { label: "HELD FOR APPROVAL", tone: "bg-accent-soft text-accent" },
  RATE_LIMITED: { label: "RATE_LIMITED", tone: "border border-line-strong text-muted" },
  INVALID_ARGS: { label: "INVALID_ARGS", tone: "border border-line-strong text-muted" },
};

export function DecisionBadge({ decision, className }: { decision: Decision; className?: string }) {
  const { label, tone } = DECISION[decision];
  return (
    <span
      className={cn(
        "inline-flex h-5 items-center rounded-xs px-1.5 font-mono text-2xs font-medium tracking-wide whitespace-nowrap uppercase",
        tone,
        className,
      )}
    >
      {label}
    </span>
  );
}

export function Tag({ children, className }: { children: React.ReactNode; className?: string }) {
  return <Badge className={className}>{children}</Badge>;
}
