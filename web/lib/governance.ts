import "server-only";

import { type ApiResult, apiGet } from "@/lib/api";
import { type AuditFilters, auditQuery } from "@/lib/governance-format";

/** `GET /v1/agents` (gateway/internal/store/governance.go). */
export type AgentRow = {
  id: string;
  name: string;
  client_id: string;
  created_by: string;
  created_at: string;
  revoked_at: string | null;
  grants: string[];
};

export type ToolRow = {
  name: string;
  description: string;
  risk: "low" | "high";
  enabled: boolean;
  available: boolean;
};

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
  stage_us: Record<string, number>;
  total_us: number;
  created_at: string;
  /** Later identical refusals in the same minute counted into this row (0 for most rows). */
  suppressed_count: number;
};

export function listAgents(): Promise<ApiResult<{ agents: AgentRow[] }>> {
  return apiGet("/v1/agents");
}

export function listTools(): Promise<ApiResult<{ tools: ToolRow[] }>> {
  return apiGet("/v1/tools");
}

export function listAudit(filters: AuditFilters): Promise<ApiResult<{ events: AuditEvent[]; next_cursor: string | null }>> {
  const query = auditQuery(filters);
  return apiGet(`/v1/audit${query}${query ? "&" : "?"}limit=50`);
}

/** Where agents reach the gateway; shown in the MCP config snippet. */
export function gatewayPublicUrl(): string {
  return process.env.GATEWAY_PUBLIC_URL ?? process.env.API_URL ?? "http://localhost:8001";
}
