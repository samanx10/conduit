import "server-only";

import { type ApiResult, apiGet, apiPut } from "@/lib/api";
import { type AuditFilters, gatewayAdminQuery, gatewayAuditQuery } from "@/lib/audit-format";

/** A refused call counted into a summarised row (newest first, at most 10). */
export type RefusalSample = {
  trace_id: string | null;
  /** SHA-256 of the redacted arguments: tells repeats apart without showing them twice. */
  args_sha256: string;
  preview: string;
  at: string;
};

/** One row of `GET /v1/audit` (gateway/internal/audit). */
export type AuditEvent = {
  id: number;
  agent_id: string;
  tool: string;
  args: unknown;
  decision: string;
  stage: string;
  reason: string | null;
  error: string | null;
  trace_id: string | null;
  /** The held call this row belongs to, when there is one. */
  call_id: string | null;
  /** Who acted on the call: a user id, or `agent:<id>` for a withdraw. */
  actor: string | null;
  actor_name: string | null;
  trace_url: string | null;
  caller: unknown;
  stage_us: Record<string, number>;
  total_us: number;
  created_at: string;
  /** Later identical refusals in the same minute counted into this row (0 for most rows). */
  suppressed_count: number;
  samples?: RefusalSample[];
  /** Later identical get_call_status polls (same call, same state) counted into this row. */
  repeat_count: number;
};

export type AuditPage = { events: AuditEvent[]; next_cursor: string | null };

/** One admin change (`GET /v1/audit/admin`, gateway/internal/adminlog). */
export type AdminEvent = {
  id: number;
  actor: string;
  actor_name: string;
  action: string;
  target_type: string;
  target_id: string;
  detail: Record<string, unknown> | null;
  created_at: string;
};

export type AdminPage = { events: AdminEvent[]; next_cursor: string | null };

export function listAuditEvents(filters: AuditFilters, extra: Record<string, string> = {}): Promise<ApiResult<AuditPage>> {
  return apiGet(`/v1/audit${gatewayAuditQuery(filters, { limit: "50", ...extra })}`);
}

export function listAdminEvents(filters: AuditFilters): Promise<ApiResult<AdminPage>> {
  return apiGet(`/v1/audit/admin${gatewayAdminQuery(filters, { limit: "50" })}`);
}

export type Retention = {
  retention_days: number | null;
  last_prune: {
    id: number;
    retention_days: number;
    cutoff: string;
    deleted_events: number;
    run_by: string;
    started_at: string;
    finished_at: string | null;
  } | null;
  oldest_event: string | null;
};

export function getRetention(): Promise<ApiResult<Retention>> {
  return apiGet("/v1/settings/retention");
}

export function setRetention(days: number | null): Promise<ApiResult<Retention>> {
  return apiPut("/v1/settings/retention", { retention_days: days });
}
