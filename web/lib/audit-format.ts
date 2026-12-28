// Pure helpers for the Audit page: filters, time ranges, the gateway query,
// export links and labels. No server-only imports, so node --test loads them.

/** The tool-call log and the admin-changes log. */
export type AuditView = "calls" | "admin";

/** Time range presets; "custom" uses since/until. */
export const RANGE_PRESETS = [
  { value: "15m", label: "Last 15 minutes", ms: 15 * 60_000 },
  { value: "1h", label: "Last hour", ms: 3_600_000 },
  { value: "24h", label: "Last 24 hours", ms: 86_400_000 },
  { value: "7d", label: "Last 7 days", ms: 7 * 86_400_000 },
] as const;
export type RangePreset = (typeof RANGE_PRESETS)[number]["value"] | "custom";

/** Every decision an audit row can carry (the pipeline's, plus the lifecycle's). */
export const AUDIT_DECISIONS = [
  "ALLOWED",
  "DENIED",
  "PENDING_APPROVAL",
  "APPROVED",
  "REJECTED",
  "EXPIRED",
  "WITHDRAWN",
  "RATE_LIMITED",
  "INVALID_ARGS",
  "ERROR",
] as const;

export type AuditFilters = {
  view: AuditView;
  agent_id?: string;
  tool?: string;
  decision?: string;
  trace_id?: string;
  call_id?: string;
  /** Who acted: a user id, or `agent:<id>` for a withdraw. */
  actor?: string;
  range?: RangePreset;
  /** RFC 3339, only with range=custom. */
  since?: string;
  until?: string;
  /** The system tools' own rows (get_call_status, withdraw_call) are hidden unless this is set. */
  system?: boolean;
  cursor?: string;
  /** Admin changes: an exact action or a prefix ending in "." (`grant.`). */
  action?: string;
  target_type?: string;
  target_id?: string;
};

type Params = Record<string, string | string[] | undefined>;

function first(value: string | string[] | undefined): string | undefined {
  const v = Array.isArray(value) ? value[0] : value;
  const trimmed = v?.trim();
  return trimmed ? trimmed.slice(0, 200) : undefined;
}

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const TOOL = /^[a-z][a-z0-9_]{0,63}$/;
const ACTION = /^[a-z_]+(\.[a-z_]*)?$/;
const ID = /^[1-9][0-9]{0,17}$/;

/** A date input's value or an RFC 3339 string, as RFC 3339 UTC; undefined when it is not a date. */
export function toRfc3339(value: string | undefined): string | undefined {
  if (!value) return undefined;
  // `datetime-local` gives "2026-12-23T10:00" with no zone: read it as UTC, as the page labels it.
  const withZone = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2})?$/.test(value) ? `${value}Z` : value;
  const ms = Date.parse(withZone);
  if (!Number.isFinite(ms)) return undefined;
  return new Date(ms).toISOString().replace(/\.000Z$/, "Z");
}

/** For a `datetime-local` input: "2026-12-23T10:00" (UTC). */
export function toLocalInput(rfc3339: string | undefined): string {
  if (!rfc3339) return "";
  const ms = Date.parse(rfc3339);
  return Number.isFinite(ms) ? new Date(ms).toISOString().slice(0, 16) : "";
}

/** Read filters from the page URL defensively: malformed values are dropped, not passed on. */
export function parseAuditFilters(params: Params): AuditFilters {
  const out: AuditFilters = { view: first(params.view) === "admin" ? "admin" : "calls" };
  const agent = first(params.agent_id);
  if (agent && UUID.test(agent)) out.agent_id = agent.toLowerCase();
  const tool = first(params.tool);
  if (tool && TOOL.test(tool)) out.tool = tool;
  const decision = first(params.decision);
  if (decision && (AUDIT_DECISIONS as readonly string[]).includes(decision)) out.decision = decision;
  const trace = first(params.trace_id);
  if (trace && /^[\x21-\x7e]{1,128}$/.test(trace)) out.trace_id = trace;
  const call = first(params.call_id);
  if (call && UUID.test(call)) out.call_id = call.toLowerCase();
  const actor = first(params.actor);
  if (actor && /^[\x21-\x7e]{1,128}$/.test(actor)) out.actor = actor;
  const range = first(params.range);
  // Dates typed in with no range picked mean "between these".
  if (range === "custom" || (!range && (first(params.since) || first(params.until)))) {
    const since = toRfc3339(first(params.since));
    const until = toRfc3339(first(params.until));
    if (since || until) {
      out.range = "custom";
      if (since) out.since = since;
      if (until) out.until = until;
    }
  } else if (RANGE_PRESETS.some((p) => p.value === range)) {
    out.range = range as RangePreset;
  }
  if (first(params.system) === "1") out.system = true;
  const cursor = first(params.cursor);
  if (cursor && ID.test(cursor)) out.cursor = cursor;
  const action = first(params.action);
  if (action && ACTION.test(action)) out.action = action;
  const targetType = first(params.target_type);
  if (targetType && /^[a-z_]{1,40}$/.test(targetType)) out.target_type = targetType;
  const targetId = first(params.target_id);
  if (targetId && /^[\x21-\x7e]{1,128}$/.test(targetId)) out.target_id = targetId;
  return out;
}

const PAGE_KEYS = [
  "agent_id",
  "tool",
  "decision",
  "trace_id",
  "call_id",
  "actor",
  "range",
  "since",
  "until",
  "cursor",
  "action",
  "target_type",
  "target_id",
] as const;

/** The page URL for a set of filters; parseAuditFilters(auditHref(f)) gives f back. */
export function auditHref(filters: AuditFilters): string {
  const params = new URLSearchParams();
  if (filters.view === "admin") params.set("view", "admin");
  for (const key of PAGE_KEYS) {
    const value = filters[key];
    if (value) params.set(key, value);
  }
  if (filters.system) params.set("system", "1");
  const query = params.toString();
  return `/app/audit${query ? `?${query}` : ""}`;
}

/** The filters with some changed; a change always starts from the newest page. */
export function withFilters(filters: AuditFilters, change: Partial<AuditFilters>): AuditFilters {
  return { ...filters, cursor: undefined, ...change };
}

/** since/until for the gateway: a preset counts back from now; custom passes through. */
export function resolveRange(filters: AuditFilters, now: number = Date.now()): { since?: string; until?: string } {
  if (filters.range === "custom") return { since: filters.since, until: filters.until };
  const preset = RANGE_PRESETS.find((p) => p.value === filters.range);
  if (!preset) return {};
  return { since: new Date(now - preset.ms).toISOString() };
}

/**
 * The gateway's `/v1/audit` query for the tool-call log (list, live tail and
 * export share it). `extra` adds limit, after or format.
 */
export function gatewayAuditQuery(
  filters: AuditFilters,
  extra: Record<string, string> = {},
  now: number = Date.now(),
): string {
  const params = new URLSearchParams();
  for (const key of ["agent_id", "tool", "decision", "trace_id", "call_id", "actor", "cursor"] as const) {
    const value = filters[key];
    if (value) params.set(key, value);
  }
  const { since, until } = resolveRange(filters, now);
  if (since) params.set("since", since);
  if (until) params.set("until", until);
  if (!filters.system) params.set("hide_system", "1");
  for (const [k, v] of Object.entries(extra)) params.set(k, v);
  const query = params.toString();
  return query ? `?${query}` : "";
}

/** The gateway's `/v1/audit/admin` query. */
export function gatewayAdminQuery(filters: AuditFilters, extra: Record<string, string> = {}, now: number = Date.now()): string {
  const params = new URLSearchParams();
  for (const key of ["action", "target_type", "target_id", "actor", "cursor"] as const) {
    const value = filters[key];
    if (value) params.set(key, value);
  }
  const { since, until } = resolveRange(filters, now);
  if (since) params.set("since", since);
  if (until) params.set("until", until);
  for (const [k, v] of Object.entries(extra)) params.set(k, v);
  const query = params.toString();
  return query ? `?${query}` : "";
}

/**
 * The browser-facing proxy (app/api/audit/...) takes the page's own filters,
 * not the gateway's: the range is resolved on the server at request time.
 */
export function proxyQuery(filters: AuditFilters, extra: Record<string, string> = {}): string {
  const params = new URLSearchParams();
  for (const key of ["agent_id", "tool", "decision", "trace_id", "call_id", "actor", "range", "since", "until"] as const) {
    const value = filters[key];
    if (value) params.set(key, value);
  }
  if (filters.system) params.set("system", "1");
  for (const [k, v] of Object.entries(extra)) params.set(k, v);
  const query = params.toString();
  return query ? `?${query}` : "";
}

export function exportHref(filters: AuditFilters, format: "csv" | "ndjson"): string {
  return `/api/audit/export${proxyQuery(filters, { format })}`;
}

/** True when any tool-call filter narrows the log (the system toggle does not count). */
export function isFiltered(filters: AuditFilters): boolean {
  if (filters.view === "admin") return Boolean(filters.action || filters.target_type || filters.target_id || filters.actor || filters.range);
  return Boolean(
    filters.agent_id ||
      filters.tool ||
      filters.decision ||
      filters.trace_id ||
      filters.call_id ||
      filters.actor ||
      filters.range,
  );
}

/**
 * A system-tool row that later identical calls were counted into: status
 * polls for get_call_status, repeated requests for anything else (a second
 * withdraw_call of the same call).
 */
export function repeatLabel(count: number | undefined, tool = "get_call_status"): string | null {
  if (!count || count <= 0) return null;
  const noun = tool === "get_call_status" ? "poll" : "request";
  return `and ${count.toLocaleString("en-US")} more identical ${noun}${count === 1 ? "" : "s"}`;
}

/** Admin actions (gateway/internal/adminlog) in plain words. */
const ACTIONS: Record<string, string> = {
  "agent.create": "Created an agent",
  "agent.revoke": "Revoked an agent",
  "agent.rotate": "Rotated an agent's secret",
  "agent.rename": "Renamed an agent",
  "agent.groups": "Changed an agent's groups",
  "agent.mcp_key.create": "Created an MCP key",
  "agent.mcp_key.revoke": "Revoked an MCP key",
  "agent.unmanage": "Stopped managing an agent in code",
  "grant.add": "Granted a tool",
  "grant.remove": "Removed a grant",
  "grant.batch": "Changed several grants",
  "tool.create": "Added a tool",
  "tool.update": "Changed a tool",
  "tool.disable": "Disabled a tool",
  "tool.review": "Reviewed an MCP server's tools",
  "cli.login.approve": "Approved a CLI sign-in",
  "cli.login.deny": "Refused a CLI sign-in",
  "upstream.create": "Added an MCP server",
  "upstream.update": "Changed an MCP server",
  "upstream.delete": "Removed an MCP server",
  "model_key.set": "Set the answer model key",
  "model_key.clear": "Removed the answer model key",
  "document.delete": "Deleted a document",
  "document.acl": "Changed who can read a document",
  "member.invite": "Invited a member",
  "member.role": "Changed a member's role",
  "member.remove": "Removed a member",
  "member.uninvite": "Cancelled an invitation",
  "member.join": "Joined the workspace",
  "member.leave": "Left the workspace",
  "group.create": "Created a group",
  "group.delete": "Deleted a group",
  "group.member_add": "Added someone to a group",
  "group.member_remove": "Removed someone from a group",
  "apikey.create": "Created an API key",
  "apikey.revoke": "Revoked an API key",
  "policy.set": "Changed an approval rule",
  "policy.unmanage": "Stopped managing an approval rule in code",
  "channel.create": "Added a notification channel",
  "channel.update": "Changed a notification channel",
  "channel.delete": "Removed a notification channel",
  "config.apply": "Applied a config file",
  "audit_retention.set": "Changed audit retention",
  "sample_data.add": "Added the sample people and accounts",
  "sample_data.clear": "Removed the sample people and accounts",
  "embedding.space_set": "Changed the search embeddings",
  "embedding.reembed_cancel": "Cancelled a switch of search embeddings",
  "embedding.key_set": "Set the embeddings provider key",
  "embedding.key_clear": "Removed the embeddings provider key",
  "workspace.create": "Created the workspace",
  "workspace.rename": "Renamed the workspace",
  "workspace.transfer": "Transferred ownership",
  "workspace.self_approval": "Changed who may approve their own agents' calls",
  "workspace.delete": "Deleted the workspace",
};

export function actionLabel(action: string): string {
  return ACTIONS[action] ?? action;
}

/** The action prefixes the admin view filters by. */
export const ACTION_GROUPS = [
  { value: "agent.", label: "Agents" },
  { value: "grant.", label: "Grants" },
  { value: "tool.", label: "Tools" },
  { value: "policy.", label: "Approval rules" },
  { value: "channel.", label: "Notifications" },
  { value: "member.", label: "Members" },
  { value: "group.", label: "Groups" },
  { value: "apikey.", label: "API keys" },
  { value: "document.", label: "Documents" },
  { value: "model_key.", label: "Answer model" },
  { value: "embedding.", label: "Search embeddings" },
  { value: "config.", label: "Config as code" },
  { value: "workspace.", label: "Workspace" },
  { value: "audit_retention.", label: "Retention" },
] as const;

/** "12 days", "1 year", "Forever" for a retention setting. */
export function retentionLabel(days: number | null | undefined): string {
  if (!days) return "Forever";
  if (days % 365 === 0) return days === 365 ? "1 year" : `${days / 365} years`;
  return days === 1 ? "1 day" : `${days} days`;
}

export const RETENTION_CHOICES = [30, 90, 180, 365, 730, 2555] as const;
export const RETENTION_MIN = 7;
export const RETENTION_MAX = 3650;

/** Short id for a list: the first 8 characters of a uuid. */
export function shortId(id: string): string {
  return id.length > 12 ? id.slice(0, 8) : id;
}
