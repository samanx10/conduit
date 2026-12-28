// Pure helpers for the Approvals page (no server-only imports, so node --test can load them).

/** `tool_calls.status` (db/migrations/00030_approvals.sql, 00130_approval_lifecycle.sql). */
export type HeldCallStatus =
  | "pending"
  | "approved"
  | "rejected"
  | "expired"
  | "withdrawn"
  | "executing"
  | "execution_unknown";

export const NOTIFICATION_EVENT_LABELS: Record<string, string> = {
  "call.held": "A call is held for approval",
  "call.decided": "A held call is approved or rejected",
  "call.expired": "A held call expires unanswered",
  "call.withdrawn": "The agent withdraws a held call",
};

/** The tabs: the pending inbox, the decided history and the approval rules. */
export type ApprovalsView = "pending" | "history" | "rules";

/** Narrowing both views: one agent, one tool, or one call (a deep link from a notification). */
export type ApprovalsFilters = { agent_id?: string; tool?: string; call?: string };

export type ApprovalsParams = { view: ApprovalsView; cursor?: string } & ApprovalsFilters;

type Params = Record<string, string | string[] | undefined>;

function first(value: string | string[] | undefined): string | undefined {
  return Array.isArray(value) ? value[0] : value;
}

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const TOOL = /^[a-z][a-z0-9_]{0,63}$/;

export function isCallId(value: string | undefined): value is string {
  return value !== undefined && UUID.test(value);
}

/** `?view=history&cursor=12&tool=reset_password`, read defensively: anything odd is dropped. */
export function parseApprovalsParams(params: Params): ApprovalsParams {
  const raw = first(params.view);
  const view: ApprovalsView = raw === "history" || raw === "rules" ? raw : "pending";
  const cursor = first(params.cursor);
  const out: ApprovalsParams = { view, cursor: cursor && /^[1-9][0-9]{0,17}$/.test(cursor) ? cursor : undefined };
  const agent = first(params.agent_id)?.trim();
  if (isCallId(agent)) out.agent_id = agent.toLowerCase();
  const tool = first(params.tool)?.trim();
  if (tool && TOOL.test(tool)) out.tool = tool;
  const call = first(params.call)?.trim();
  if (isCallId(call)) out.call = call.toLowerCase();
  return out;
}

/** The gateway query for a view: the inbox is `pending`, history is everything decided. */
export function approvalsQuery(view: ApprovalsView, cursor?: string, filters: ApprovalsFilters = {}): string {
  const params = new URLSearchParams({ status: view === "pending" ? "pending" : "decided", limit: "25" });
  if (cursor) params.set("cursor", cursor);
  if (filters.agent_id) params.set("agent_id", filters.agent_id);
  if (filters.tool) params.set("tool", filters.tool);
  return `?${params.toString()}`;
}

/** Link to a view of the page. */
export function approvalsHref(view: ApprovalsView, cursor?: string, filters: ApprovalsFilters = {}): string {
  const params = new URLSearchParams();
  if (view !== "pending") params.set("view", view);
  if (cursor) params.set("cursor", cursor);
  if (filters.agent_id) params.set("agent_id", filters.agent_id);
  if (filters.tool) params.set("tool", filters.tool);
  if (filters.call) params.set("call", filters.call);
  const query = params.toString();
  return `/app/approvals${query ? `?${query}` : ""}`;
}

/** Where a call's audit trail lives. */
export function auditTrailHref(callId: string): string {
  return `/app/audit?call_id=${encodeURIComponent(callId)}`;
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

export type Countdown = {
  /** What the card shows: "4:05 left", "52 min left", "3 h 10 min left", "Expired". */
  label: string;
  /** Under five minutes: the card says so in the held colour. */
  urgent: boolean;
  expired: boolean;
  /** How soon the label next changes, so the timer ticks no faster than it must. */
  nextTickMs: number;
};

/** A live countdown to a held call's expiry, computed on the client clock. */
export function countdown(expiresAt: string, now: number = Date.now()): Countdown {
  const ms = new Date(expiresAt).getTime() - now;
  if (!Number.isFinite(ms) || ms <= 0) return { label: "Expired", urgent: true, expired: true, nextTickMs: 0 };
  const seconds = Math.ceil(ms / 1000);
  const urgent = seconds <= 300;
  if (seconds < 600) {
    const m = Math.floor(seconds / 60);
    const s = seconds % 60;
    return { label: `${m}:${String(s).padStart(2, "0")} left`, urgent, expired: false, nextTickMs: ms % 1000 || 1000 };
  }
  const minutes = Math.ceil(seconds / 60);
  const untilNextMinute = ms % 60_000 || 60_000;
  if (minutes < 60) return { label: `${minutes} min left`, urgent, expired: false, nextTickMs: untilNextMinute };
  const hours = Math.floor(minutes / 60);
  if (hours < 48) {
    const rest = minutes % 60;
    return { label: rest ? `${hours} h ${rest} min left` : `${hours} h left`, urgent, expired: false, nextTickMs: untilNextMinute };
  }
  return { label: `${Math.floor(hours / 24)} days left`, urgent, expired: false, nextTickMs: untilNextMinute };
}

/** The sidebar badge's text: nothing at zero, "99+" past 99. */
export function badgeLabel(pending: number | null | undefined): string {
  if (!pending || pending < 0 || !Number.isFinite(pending)) return "";
  return pending > 99 ? "99+" : String(Math.floor(pending));
}

/** "(3) Approvals · Conduit": the tab title carries the count, once. */
export function titleWithCount(title: string, pending: number | null | undefined): string {
  const base = title.replace(/^\(\d+\+?\)\s+/, "");
  const label = badgeLabel(pending);
  return label ? `(${label}) ${base}` : base;
}

/** `GET /v1/approvals/count`. */
export type PendingCount = {
  pending_count: number;
  newest_call_id: string | null;
  newest_requested_at: string | null;
  next_expires_at: string | null;
};

/**
 * How many held calls arrived since the inbox was rendered, for the "N new held
 * calls" pill. Decisions elsewhere only shrink the count; a new newest call, or
 * more calls than were shown, means there is something new to load.
 */
export function newSinceRender(rendered: { count: number; newestId: string | null }, live: PendingCount): number {
  if (live.pending_count <= 0) return 0;
  if (live.newest_call_id === rendered.newestId) return Math.max(0, live.pending_count - rendered.count);
  return Math.max(1, live.pending_count - rendered.count);
}

/** Arguments exactly as stored, indented for reading. Keys keep the stored order. */
export function prettyArgs(args: unknown): string {
  return JSON.stringify(args ?? {}, null, 2);
}

function argString(args: unknown, key: string): string | null {
  if (!args || typeof args !== "object" || Array.isArray(args)) return null;
  const value = (args as Record<string, unknown>)[key];
  return typeof value === "string" && value.length > 0 ? value.slice(0, 200) : null;
}

/**
 * What approving will do, in one plain sentence. Known tools get a sentence
 * built from their arguments; any other tool falls back to its name.
 */
export function effectLine(call: { tool: string; args: unknown; tool_risk?: string | null }): string {
  const email = argString(call.args, "email");
  const query = argString(call.args, "query");
  switch (call.tool) {
    case "reset_password":
      return email ? `Sends ${email} a password reset link.` : "Sends a password reset link.";
    case "lookup_user":
      return email ? `Reads the directory profile of ${email}.` : "Reads a directory profile.";
    case "search_documents":
      return query ? `Searches this workspace's documents for "${query}".` : "Searches this workspace's documents.";
    case "get_passage":
      return "Reads one passage from a document.";
    default:
      return `Runs ${call.tool} once with the arguments below.`;
  }
}

/** Who decided: "You" for the signed-in person, else their name, email or id. */
export function deciderLabel(
  call: { decided_by: string | null; decided_by_name?: string | null; decided_by_email?: string | null },
  me: string | null,
): string | null {
  if (!call.decided_by) return null;
  if (me && call.decided_by === me) return "You";
  return call.decided_by_name || call.decided_by_email || call.decided_by;
}

/** "tracebase · it-triage · v3" from the caller's `_meta.caller`, or null. */
export function callerLabel(caller: unknown): string | null {
  if (!caller || typeof caller !== "object" || Array.isArray(caller)) return null;
  const c = caller as Record<string, unknown>;
  const parts = [c.product, c.agent, c.version].filter((v): v is string => typeof v === "string" && v.length > 0);
  return parts.length ? parts.join(" · ") : null;
}

/** The caller's product name for a link ("Open run in Tracebase"), title-cased. */
export function callerProduct(caller: unknown): string | null {
  if (!caller || typeof caller !== "object" || Array.isArray(caller)) return null;
  const product = (caller as Record<string, unknown>).product;
  if (typeof product !== "string" || !product) return null;
  return product.charAt(0).toUpperCase() + product.slice(1);
}

/** Only http(s) links are ever rendered, whatever the gateway stored. */
export function safeHttpUrl(url: string | null | undefined): string | null {
  if (!url) return null;
  try {
    const u = new URL(url);
    return u.protocol === "https:" || u.protocol === "http:" ? u.toString() : null;
  } catch {
    return null;
  }
}

/** The history row's outcome label (also its badge text). */
export function statusLabel(status: HeldCallStatus): string {
  switch (status) {
    case "pending":
      return "HELD FOR APPROVAL";
    case "approved":
      return "APPROVED";
    case "rejected":
      return "REJECTED";
    case "expired":
      return "EXPIRED";
    case "withdrawn":
      return "WITHDRAWN";
    case "executing":
      return "RUNNING";
    case "execution_unknown":
      return "OUTCOME UNKNOWN";
  }
}

/** What a decided call did, in one line. */
export function executionSummary(call: {
  status: HeldCallStatus;
  executed_at: string | null;
  error: string | null;
}): string {
  if (call.status === "rejected") return "Never ran: rejected.";
  if (call.status === "expired") return "Never ran: nobody decided before it expired.";
  if (call.status === "withdrawn") return "Never ran: withdrawn by the agent.";
  if (call.status === "pending") return "Waiting for a decision.";
  if (call.status === "executing") return "Approved and running now.";
  if (call.status === "execution_unknown")
    return "Outcome unknown: the run started but the gateway never recorded how it ended. Check the target system before asking again.";
  if (!call.executed_at) return "Approved; the run has not finished yet.";
  if (call.error === "REVOKED")
    return "Never ran: the agent was revoked or lost the grant after the approval (REVOKED).";
  if (call.error === "UNAVAILABLE") return "Never ran: the tool was no longer available (UNAVAILABLE).";
  if (call.error === "NOT_FOUND") return "Ran once: nothing matched (NOT_FOUND).";
  if (call.error) return `Ran once and failed (${call.error}).`;
  return "Ran once.";
}

/**
 * Why Approve is off for this person, or null when it isn't. The gateway sets
 * `self_approval_blocked` on a pending call made by the viewer's own agent when
 * another admin has to approve it (the workspace's self-approval rule), so the
 * inbox says so before the click instead of refusing after it.
 */
export function selfApprovalNote(call: { status: string; self_approval_blocked?: boolean }): string | null {
  if (call.status !== "pending" || !call.self_approval_blocked) return null;
  return "You created the agent that made this call, so another admin has to approve it. You can still reject it.";
}

/** The toast after a decision: what happened, in a few words. */
export function decisionToast(call: {
  tool: string;
  status: HeldCallStatus;
  executed_at: string | null;
  error: string | null;
}): { title: string; tone: "success" | "error" | "info" } {
  if (call.status === "rejected") return { title: `Rejected ${call.tool}. It will not run.`, tone: "info" };
  if (call.status === "execution_unknown") return { title: `Approved ${call.tool}, but its outcome is unknown.`, tone: "error" };
  if (call.status !== "approved") return { title: `${call.tool} is ${statusLabel(call.status).toLowerCase()}.`, tone: "info" };
  if (!call.executed_at) return { title: `Approved ${call.tool}. It is running.`, tone: "info" };
  if (call.error) return { title: `Approved ${call.tool}. ${executionSummary(call)}`, tone: "error" };
  return { title: `Approved ${call.tool}. It ran once.`, tone: "success" };
}

export type InboxKey = "next" | "previous" | "approve" | "reject" | "select" | "help" | null;

/**
 * Inbox shortcuts: j and k move between cards, a approves, r starts a
 * rejection, x selects. Nothing fires while typing, or with a modifier held
 * (the browser's own shortcuts stay its own).
 */
export function inboxKey(event: {
  key: string;
  altKey?: boolean;
  ctrlKey?: boolean;
  metaKey?: boolean;
  target?: { tagName?: string; isContentEditable?: boolean } | null;
}): InboxKey {
  if (event.altKey || event.ctrlKey || event.metaKey) return null;
  const tag = event.target?.tagName?.toUpperCase();
  if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || event.target?.isContentEditable) return null;
  switch (event.key) {
    case "j":
    case "ArrowDown":
      return "next";
    case "k":
    case "ArrowUp":
      return "previous";
    case "a":
      return "approve";
    case "r":
      return "reject";
    case "x":
      return "select";
    case "?":
      return "help";
    default:
      return null;
  }
}

/** Tools every agent has, outside grants and rules (registry.SystemNames on the gateway). */
export const SYSTEM_TOOLS = ["get_call_status", "withdraw_call"] as const;

export function isSystemTool(name: string): boolean {
  return (SYSTEM_TOOLS as readonly string[]).includes(name);
}

/** Policy modes (db/migrations/00140_oversight.sql) and what each does, plainly. */
export const POLICY_MODES = [
  { mode: "hold", label: "Hold for approval", help: "Every call waits for a person." },
  { mode: "allow", label: "Allow", help: "Calls run without approval, even for a high-risk tool." },
  { mode: "deny", label: "Deny", help: "Calls are refused at the risk gate." },
] as const;
export type PolicyMode = (typeof POLICY_MODES)[number]["mode"];

export function isPolicyMode(value: string): value is PolicyMode {
  return POLICY_MODES.some((m) => m.mode === value);
}

/** "15 min", "2 h", "3 days" for a policy's hold time; null means the gateway default. */
export function ttlLabel(seconds: number | null | undefined): string {
  if (!seconds) return "Default";
  if (seconds % 86_400 === 0) return `${seconds / 86_400} ${seconds === 86_400 ? "day" : "days"}`;
  if (seconds % 3600 === 0) return `${seconds / 3600} h`;
  return `${Math.round(seconds / 60)} min`;
}
