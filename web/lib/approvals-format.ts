// Pure helpers for the Approvals page (no server-only imports, so node --test can load them).

/** `tool_calls.status` (db/migrations/00030_approvals.sql). */
export type HeldCallStatus = "pending" | "approved" | "rejected" | "expired";

/** The two tabs: the pending inbox and the decided history. */
export type ApprovalsView = "pending" | "history";

type Params = Record<string, string | string[] | undefined>;

function first(value: string | string[] | undefined): string | undefined {
  return Array.isArray(value) ? value[0] : value;
}

/** `?view=history&cursor=12`, read defensively: anything odd falls back to the inbox. */
export function parseApprovalsParams(params: Params): { view: ApprovalsView; cursor?: string } {
  const view = first(params.view) === "history" ? "history" : "pending";
  const cursor = first(params.cursor);
  return { view, cursor: cursor && /^[1-9][0-9]{0,17}$/.test(cursor) ? cursor : undefined };
}

/** The gateway query for a view: the inbox is `pending`, history is everything decided. */
export function approvalsQuery(view: ApprovalsView, cursor?: string): string {
  const params = new URLSearchParams({ status: view === "pending" ? "pending" : "decided", limit: "25" });
  if (cursor) params.set("cursor", cursor);
  return `?${params.toString()}`;
}

/** Link to a view of the page. */
export function approvalsHref(view: ApprovalsView, cursor?: string): string {
  const params = new URLSearchParams();
  if (view === "history") params.set("view", "history");
  if (cursor) params.set("cursor", cursor);
  const query = params.toString();
  return `/app/approvals${query ? `?${query}` : ""}`;
}

/** "in 23 h", "in 12 min", "expired": how long a pending call still waits. */
export function expiresIn(expiresAt: string, now: Date = new Date()): string {
  const ms = new Date(expiresAt).getTime() - now.getTime();
  if (!Number.isFinite(ms) || ms <= 0) return "expired";
  const minutes = Math.floor(ms / 60_000);
  if (minutes < 1) return "in under a minute";
  if (minutes < 60) return `in ${minutes} min`;
  const hours = Math.floor(minutes / 60);
  if (hours < 48) return `in ${hours} h`;
  return `in ${Math.floor(hours / 24)} days`;
}

/** Arguments exactly as stored, indented for reading. Keys keep the stored order. */
export function prettyArgs(args: unknown): string {
  return JSON.stringify(args ?? {}, null, 2);
}

/** What a decided call did, in one line. */
export function executionSummary(call: {
  status: HeldCallStatus;
  executed_at: string | null;
  error: string | null;
}): string {
  if (call.status === "rejected") return "Never ran: rejected.";
  if (call.status === "expired") return "Never ran: nobody decided before it expired.";
  if (call.status === "pending") return "Waiting for a decision.";
  if (!call.executed_at) return "Approved, but no execution was recorded. It will not be retried automatically.";
  if (call.error === "REVOKED")
    return "Never ran: the agent was revoked or lost the grant after the approval (REVOKED).";
  if (call.error === "UNAVAILABLE") return "Never ran: the tool was no longer available (UNAVAILABLE).";
  if (call.error === "NOT_FOUND") return "Ran once: nothing matched (NOT_FOUND).";
  if (call.error) return `Ran once and failed (${call.error}).`;
  return "Ran once.";
}
