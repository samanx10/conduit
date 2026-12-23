import "server-only";

import { type ApiResult, apiGet } from "@/lib/api";
import type { Overview, Usage, WorkspaceSettings, ApiKeyRow } from "@/lib/workspace-format";

/** The gateway's view of the workspace (gateway/internal/server/routes_workspace.go). */

export function getOverview(): Promise<ApiResult<Overview>> {
  return apiGet<Overview>("/v1/workspace/overview");
}

export function getUsage(): Promise<ApiResult<Usage>> {
  return apiGet<Usage>("/v1/workspace/usage");
}

export function getWorkspaceSettings(): Promise<ApiResult<{ settings: WorkspaceSettings }>> {
  return apiGet<{ settings: WorkspaceSettings }>("/v1/workspace/settings");
}

export function listApiKeys(): Promise<ApiResult<{ api_keys: ApiKeyRow[] }>> {
  return apiGet<{ api_keys: ApiKeyRow[] }>("/v1/settings/api-keys");
}
