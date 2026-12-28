import "server-only";

import { type ApiResult, apiGet } from "@/lib/api";
import type { Managed } from "@/lib/config-as-code";
import {
  type ApprovalsFilters,
  type ApprovalsView,
  approvalsQuery,
  type HeldCallStatus,
  type PendingCount,
  type PolicyMode,
} from "@/lib/approvals-format";

/** One held call, as `GET /v1/approvals` returns it (gateway/internal/approvals). */
export type HeldCall = {
  call_id: string;
  agent_id: string;
  agent_name: string | null;
  /** Who created the agent (for an agent an API key made, the key's creator); a rule can stop them approving its calls. */
  agent_created_by: string | null;
  /** Set for the viewer: their own agent's pending call, which another admin has to approve. */
  self_approval_blocked?: boolean;
  tool: string;
  /** From the tool registry, so the person deciding sees what the tool does. */
  tool_description: string;
  tool_risk: "low" | "high" | string;
  /** Exactly what the agent sent; this, and only this, runs on approve. */
  args: unknown;
  trace_id: string | null;
  /** The caller's run page (from `_meta.trace_url`), http(s) only. */
  trace_url: string | null;
  /** `_meta.caller`: product, agent and version strings. */
  caller: unknown;
  requested_audit_id: number | null;
  status: HeldCallStatus;
  decided_by: string | null;
  decided_by_name: string | null;
  decided_by_email: string | null;
  decided_at: string | null;
  reason: string | null;
  execution_started_at: string | null;
  executed_at: string | null;
  result: unknown;
  error: string | null;
  requested_at: string;
  expires_at: string;
  /** This call re-requests an earlier one whose outcome was unknown. */
  retry_of: string | null;
  /** A later call re-requested this one. */
  retried_as: string | null;
};

export type HeldCallPage = { approvals: HeldCall[]; next_cursor: string | null; pending_count: number };

export function listApprovals(view: ApprovalsView, cursor?: string, filters: ApprovalsFilters = {}): Promise<ApiResult<HeldCallPage>> {
  return apiGet(`/v1/approvals${approvalsQuery(view, cursor, filters)}`);
}

export async function getApproval(id: string): Promise<ApiResult<HeldCall>> {
  const result = await apiGet<{ approval: HeldCall }>(`/v1/approvals/${encodeURIComponent(id)}`);
  return result.ok ? { ok: true, data: result.data.approval } : result;
}

/** Just the number of calls waiting for a person (Overview). */
export async function pendingApprovals(): Promise<ApiResult<number>> {
  const result = await apiGet<PendingCount>("/v1/approvals/count");
  return result.ok ? { ok: true, data: result.data.pending_count } : result;
}

export function pendingCount(): Promise<ApiResult<PendingCount>> {
  return apiGet("/v1/approvals/count");
}

/** One approval rule (`GET /v1/policies`). */
export type Policy = {
  id: string;
  tool: string;
  agent_id: string | null;
  agent_name: string | null;
  mode: PolicyMode;
  ttl_seconds: number | null;
  require_distinct_from_creator: boolean;
  updated_by: string;
  updated_at: string;
  /** Set when a file manages the rule (config as code), with what drifted since its last apply. */
  managed: Managed | null;
};

export function listPolicies(): Promise<ApiResult<{ policies: Policy[] }>> {
  return apiGet("/v1/policies");
}

export type DeliveryState = "pending" | "retrying" | "delivered" | "failed";

export type Delivery = {
  id: number;
  event: string;
  call_id: string | null;
  attempts: number;
  next_attempt_at: string;
  delivered_at: string | null;
  failed_at: string | null;
  last_status: number | null;
  last_error: string | null;
  created_at: string;
  state: DeliveryState;
};

/** One notification channel (`GET /v1/settings/notifications`). The URL and secret never come back. */
export type Channel = {
  id: string;
  kind: "webhook" | "slack" | "slack_app" | "email";
  name: string;
  /** The host a webhook or Slack URL points at. */
  target_hint: string;
  recipients: string[];
  events: string[];
  enabled: boolean;
  created_by: string;
  created_at: string;
  updated_at: string;
  last_delivery: Delivery | null;
  reconnect?: boolean;
};

export type ChannelList = { channels: Channel[]; events: string[]; sealing: boolean; slack_enabled?: boolean };

export function listChannels(): Promise<ApiResult<ChannelList>> {
  return apiGet("/v1/settings/notifications");
}

export function listDeliveries(id: string): Promise<ApiResult<{ deliveries: Delivery[] }>> {
  return apiGet(`/v1/settings/notifications/${encodeURIComponent(id)}/deliveries?limit=10`);
}
