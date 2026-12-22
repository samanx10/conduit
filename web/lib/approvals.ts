import "server-only";

import { type ApiResult, apiGet } from "@/lib/api";
import { type ApprovalsView, approvalsQuery, type HeldCallStatus } from "@/lib/approvals-format";

/** One held call, as `GET /v1/approvals` returns it (gateway/internal/approvals). */
export type HeldCall = {
  call_id: string;
  agent_id: string;
  agent_name: string | null;
  tool: string;
  /** Exactly what the agent sent; this, and only this, runs on approve. */
  args: unknown;
  trace_id: string | null;
  requested_audit_id: number | null;
  status: HeldCallStatus;
  decided_by: string | null;
  decided_at: string | null;
  reason: string | null;
  executed_at: string | null;
  result: unknown;
  error: string | null;
  requested_at: string;
  expires_at: string;
};

export type HeldCallPage = { approvals: HeldCall[]; next_cursor: string | null; pending_count: number };

export function listApprovals(view: ApprovalsView, cursor?: string): Promise<ApiResult<HeldCallPage>> {
  return apiGet(`/v1/approvals${approvalsQuery(view, cursor)}`);
}

/** Just the number of calls waiting for a person (Overview). */
export async function pendingApprovals(): Promise<ApiResult<number>> {
  const result = await apiGet<HeldCallPage>("/v1/approvals?status=pending&limit=1");
  return result.ok ? { ok: true, data: result.data.pending_count } : result;
}
