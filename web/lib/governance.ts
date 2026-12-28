import "server-only";

import { cache } from "react";

import { type ApiResult, apiGet } from "@/lib/api";
import type { ConfigManifest, Managed } from "@/lib/config-as-code";
import { type ConnectUrls, connectUrls, type Snippets } from "@/lib/connect";
import { type AuditFilters, auditQuery } from "@/lib/governance-format";
import type { Upstream, UpstreamDetail } from "@/lib/upstreams";

/** `GET /v1/agents` (gateway/internal/store/governance.go). */
export type AgentRow = {
  id: string;
  name: string;
  description: string;
  client_id: string;
  created_by: string;
  created_at: string;
  revoked_at: string | null;
  grants: string[];
  groups: string[];
  last_token_at: string | null;
  last_call_at: string | null;
  secret_rotated_at: string | null;
  old_secret_valid_until: string | null;
  calls_24h?: { allowed: number; denied: number; held: number };
  active_mcp_keys: number;
  /** Set when a file manages the agent (config as code), with what drifted since its last apply. */
  managed: Managed | null;
};

export type ToolRow = {
  name: string;
  description: string;
  input_schema: unknown;
  risk: "low" | "high";
  enabled: boolean;
  available: boolean;
  /** The MCP server a workspace tool came from; null for a built-in. */
  server: string | null;
  /** `risk` as the gateway applies it now: a changed tool is held whatever it was. */
  effective_risk: "low" | "high";
};

/** `GET /v1/presets` (gateway/internal/server/presets.go). */
export type PresetRow = {
  slug: string;
  title: string;
  description: string;
  tools: { name: string; risk: "low" | "high" | ""; available: boolean }[];
  sample_people: boolean;
  tracebase?: boolean;
};

/** An agent's MCP key as the gateway lists it: never the key itself. */
export type McpKeyRow = {
  id: string;
  agent_id: string;
  name: string;
  last4: string;
  created_by: string;
  created_at: string;
  expires_at: string;
  last_used_at: string | null;
  revoked_at: string | null;
};

/** The `connect` object of create, rotation and new keys (contract K4). */
export type Connect = ConnectUrls & {
  resource_metadata_url?: string;
  connection_string?: string;
  snippets: Snippets;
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

/** The workspace as a config manifest, to start a conduit.yaml from (`GET /v1/config/export`). */
export function exportConfig(): Promise<ApiResult<ConfigManifest>> {
  return apiGet("/v1/config/export");
}

export function listTools(): Promise<ApiResult<{ tools: ToolRow[] }>> {
  return apiGet("/v1/tools");
}

export function listUpstreams(): Promise<ApiResult<{ upstreams: Upstream[] }>> {
  return apiGet("/v1/upstreams");
}

export function getUpstream(id: string): Promise<ApiResult<UpstreamDetail>> {
  return apiGet(`/v1/upstreams/${encodeURIComponent(id)}`);
}

export function listPresets(): Promise<ApiResult<{ presets: PresetRow[] }>> {
  return apiGet("/v1/presets");
}

export function listMcpKeys(agentId: string): Promise<ApiResult<{ keys: McpKeyRow[] }>> {
  return apiGet(`/v1/agents/${encodeURIComponent(agentId)}/mcp-keys`);
}

export function getSampleDirectory(): Promise<ApiResult<{ people: number; accounts: number }>> {
  return apiGet("/v1/sample-directory");
}

export function listAudit(filters: AuditFilters): Promise<ApiResult<{ events: AuditEvent[]; next_cursor: string | null }>> {
  const query = auditQuery(filters);
  return apiGet(`/v1/audit${query}${query ? "&" : "?"}limit=50`);
}

const API_URL = process.env.API_URL ?? "http://localhost:8000";

/**
 * Where agents reach the gateway and where this app lives, as the gateway
 * publishes them at /.well-known/conduit (from its GATEWAY_PUBLIC_URL). The
 * web app's own API_URL is never used for this: inside a compose network it
 * is a service name agents can't resolve (audit XDX-03). If the gateway can't
 * be asked, GATEWAY_PUBLIC_URL here, then localhost.
 */
export const getConnectUrls = cache(async (): Promise<ConnectUrls> => {
  try {
    const res = await fetch(`${API_URL}/.well-known/conduit`, { cache: "no-store", signal: AbortSignal.timeout(3_000) });
    if (res.ok) {
      const doc = (await res.json()) as Partial<ConnectUrls>;
      if (doc.gateway_url && doc.mcp_url && doc.token_url) {
        return connectUrls(doc.gateway_url, doc.web_url || webPublicUrl());
      }
    }
  } catch {
    // Fall through to the configured value.
  }
  return connectUrls(process.env.GATEWAY_PUBLIC_URL ?? "http://localhost:8001", webPublicUrl());
});

function webPublicUrl(): string {
  return process.env.BETTER_AUTH_URL ?? "http://localhost:3001";
}

/** Tracebase's web app, for the "Open in Tracebase" link (TRACEBASE_WEB_URL). */
export function tracebaseWebUrl(): string {
  return process.env.TRACEBASE_WEB_URL ?? "http://localhost:3002";
}
