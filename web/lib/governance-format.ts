// Pure helpers for the governance pages (agents, grants, audit). No server-only
// imports, so they run under `node --test`.

/** Microseconds from the audit row: `412 µs`, `1.84 ms`, `1.20 s`. */
export function formatMicros(us: number): string {
  if (us < 1000) return `${Math.round(us)} µs`;
  if (us < 1_000_000) return `${(us / 1000).toFixed(2)} ms`;
  return `${(us / 1_000_000).toFixed(2)} s`;
}

/** The pipeline's stages in run order, then audit. Unknown keys sort last. */
export const STAGE_ORDER = [
  "authenticate",
  "tenant",
  "agent_rate_limit",
  "grant",
  "validate",
  "rate_limit",
  "risk",
  "execute",
  "audit",
] as const;

export function orderedStages(stageUs: Record<string, number>): [string, number][] {
  const rank = (name: string) => {
    const i = (STAGE_ORDER as readonly string[]).indexOf(name);
    return i === -1 ? STAGE_ORDER.length : i;
  };
  return Object.entries(stageUs).sort(([a], [b]) => rank(a) - rank(b) || a.localeCompare(b));
}

/**
 * A refusal row that later identical refusals (same agent, tool and decision,
 * same minute) were counted into instead of getting rows of their own.
 */
export function suppressedLabel(count: number | undefined): string | null {
  if (!count || count <= 0) return null;
  return `and ${count.toLocaleString("en-US")} more like this`;
}

/** Pipeline overhead: every stage except the tool itself. */
export function overheadMicros(stageUs: Record<string, number>): number {
  return Object.entries(stageUs).reduce((sum, [name, us]) => (name === "execute" ? sum : sum + us), 0);
}

export type AuditFilters = {
  agent_id?: string;
  tool?: string;
  decision?: string;
  trace_id?: string;
  cursor?: string;
};

const FILTER_KEYS = ["agent_id", "tool", "decision", "trace_id", "cursor"] as const;

/** Read filters from Next's searchParams: first value only, trimmed, length-capped. */
export function parseAuditFilters(params: Record<string, string | string[] | undefined>): AuditFilters {
  const out: AuditFilters = {};
  for (const key of FILTER_KEYS) {
    const raw = params[key];
    const value = (Array.isArray(raw) ? raw[0] : raw)?.trim().slice(0, 128);
    if (value) out[key] = value;
  }
  return out;
}

/** `?agent_id=…&decision=DENIED` with empty values dropped; `""` when nothing is set. */
export function auditQuery(filters: AuditFilters): string {
  const params = new URLSearchParams();
  for (const key of FILTER_KEYS) {
    const value = filters[key];
    if (value) params.set(key, value);
  }
  const query = params.toString();
  return query ? `?${query}` : "";
}

/**
 * What an MCP client needs to call this workspace as this agent. The token comes from
 * /oauth/token with the agent's client credentials and lasts minutes, so the snippet
 * shows the exchange as well as the server entry.
 */
export function mcpConfigSnippet(gatewayUrl: string, clientId: string): { config: string; token: string } {
  const base = gatewayUrl.replace(/\/+$/, "");
  const config = JSON.stringify(
    {
      mcpServers: {
        conduit: {
          type: "http",
          url: `${base}/mcp`,
          headers: { Authorization: "Bearer ${CONDUIT_TOKEN}" },
        },
      },
    },
    null,
    2,
  );
  const token = [
    `CONDUIT_TOKEN=$(curl -s ${base}/oauth/token \\`,
    `  -d grant_type=client_credentials \\`,
    `  -d client_id=${clientId} \\`,
    `  -d client_secret="$CONDUIT_CLIENT_SECRET" | jq -r .access_token)`,
  ].join("\n");
  return { config, token };
}
