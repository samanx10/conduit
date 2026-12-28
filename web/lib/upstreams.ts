// A workspace's own MCP servers: the gateway's shapes and what the Tools
// pages derive from them. Pure, so it runs under `node --test`.

import type { Managed } from "./config-as-code.ts";

export type AuthKind = "none" | "header" | "oauth";

/** `GET /v1/upstreams` (gateway/internal/upstream/store.go). `url` is empty below admin. */
export type Upstream = {
  id: string;
  slug: string;
  name: string;
  url: string;
  host: string;
  auth_kind: AuthKind;
  transport?: "http" | "runner";
  runner_online?: boolean;
  auth_header: string | null;
  has_credential: boolean;
  enabled: boolean;
  status: "pending" | "ok" | "unreachable" | "auth_failed" | "invalid";
  last_error: string | null;
  last_synced_at: string | null;
  tools: number;
  tools_need_review: number;
  managed: Managed | null;
};

export type ToolSpec = {
  title?: string | null;
  description: string;
  input_schema: unknown;
  read_only_hint: boolean;
};

export type UpstreamTool = ToolSpec & {
  name: string;
  upstream_name: string;
  risk: "low" | "high";
  effective_risk: "low" | "high";
  review_state: "new" | "ok" | "changed" | "removed";
  /** Names the newest definition; a review sends it back. */
  spec_hash: string;
  pending: ToolSpec | null;
};

export type Skipped = { name: string; reason: string };
export type Synced = { added: number; changed: number; removed: number; skipped: Skipped[] | null };
export type UpstreamDetail = { upstream: Upstream; tools: UpstreamTool[]; sync?: Synced };

export const SLUG_PATTERN = /^[a-z][a-z0-9]{0,15}$/;

/** A short name to suggest from a server's name or URL host: `mcp.deepwiki.com` gives `deepwiki`. */
export function suggestSlug(name: string, url: string): string {
  let source = name;
  if (!source.trim()) {
    try {
      const labels = new URL(url).hostname.split(".").filter((l) => !["www", "mcp", "api"].includes(l));
      source = labels.length > 1 ? labels[labels.length - 2] : (labels[0] ?? "");
    } catch {
      return "";
    }
  }
  return source.toLowerCase().replace(/[^a-z0-9]/g, "").replace(/^[0-9]+/, "").slice(0, 16);
}

export type ToolGroups = {
  changed: UpstreamTool[];
  claimsReadOnly: UpstreamTool[];
  other: UpstreamTool[];
  reviewed: UpstreamTool[];
  removed: UpstreamTool[];
};

export function groupTools(tools: readonly UpstreamTool[]): ToolGroups {
  const groups: ToolGroups = { changed: [], claimsReadOnly: [], other: [], reviewed: [], removed: [] };
  for (const t of tools) {
    if (t.review_state === "changed") groups.changed.push(t);
    else if (t.review_state === "removed") groups.removed.push(t);
    else if (t.review_state === "ok") groups.reviewed.push(t);
    else if (t.read_only_hint) groups.claimsReadOnly.push(t);
    else groups.other.push(t);
  }
  return groups;
}

export const STATUS: Record<Upstream["status"], { dot: "queued" | "pass" | "fail"; label: string }> = {
  pending: { dot: "queued", label: "Not read yet" },
  ok: { dot: "pass", label: "Connected" },
  unreachable: { dot: "fail", label: "Unreachable" },
  auth_failed: { dot: "fail", label: "Sign-in failed" },
  invalid: { dot: "fail", label: "Not an MCP server" },
};

export function serverStatus(u: Pick<Upstream, "status" | "enabled" | "transport" | "runner_online"> &
  Partial<Pick<Upstream, "auth_kind" | "has_credential">>) {
  if (!u.enabled) return { dot: "queued", label: "Switched off" } as const;
  if (u.transport === "runner" && u.runner_online === false) {
    return { dot: "fail", label: "Runner offline" } as const;
  }
  if (u.auth_kind === "oauth" && u.status === "pending" && !u.has_credential) {
    return { dot: "queued", label: "Waiting for sign-in" } as const;
  }
  return STATUS[u.status];
}

/** What to do about a failed sync. Null while there is nothing to fix. */
export function statusFix(u: Pick<Upstream, "status" | "auth_kind" | "has_credential" | "transport" | "runner_online">): string | null {
  if (u.transport === "runner") {
    return u.runner_online === false ? "Start the MCP client that runs this server to bring it online." : null;
  }
  switch (u.status) {
    case "auth_failed":
      if (u.auth_kind === "oauth") return "Reconnect your account to restore the server's tools.";
      if (u.auth_kind === "none") return "Edit the connection to add a header. For OAuth, add a server with OAuth sign-in.";
      return u.has_credential ? "Edit the connection and enter a current credential." : "Edit the connection and enter the credential.";
    case "unreachable":
      return "Check that the server is running and reachable from the gateway, then sync again.";
    case "invalid":
      return "Check that the URL is the server's Streamable HTTP endpoint, often ending in /mcp.";
    default:
      return null;
  }
}

/** One sentence for what a sync found. */
export function syncSummary(s: Synced): string {
  const parts = [
    s.added ? `${s.added} new` : "",
    s.changed ? `${s.changed} changed` : "",
    s.removed ? `${s.removed} removed` : "",
  ].filter(Boolean);
  const skipped = s.skipped?.length ? ` Skipped ${s.skipped.map((k) => `${k.name} (${k.reason})`).join(", ")}.` : "";
  return `${parts.length ? `Synced: ${parts.join(", ")}.` : "Synced. No changes."}${skipped}`;
}

/** A schema as indented JSON with sorted keys, so before and after differ only where the server did. */
export function stableJson(value: unknown): string {
  return JSON.stringify(sortKeys(value), null, 2);
}

function sortKeys(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(sortKeys);
  if (value && typeof value === "object") {
    return Object.fromEntries(
      Object.entries(value)
        .sort(([a], [b]) => a.localeCompare(b))
        .map(([k, v]) => [k, sortKeys(v)]),
    );
  }
  return value;
}

/** Built-in tools first (server null), then each server's, as the gateway ordered them. */
export function groupByServer<T extends { server: string | null }>(tools: readonly T[]): [string | null, T[]][] {
  const groups = new Map<string | null, T[]>([[null, []]]);
  for (const t of tools) groups.set(t.server, [...(groups.get(t.server) ?? []), t]);
  return [...groups].filter(([, rows]) => rows.length > 0);
}
