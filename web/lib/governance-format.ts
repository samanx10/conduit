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

/** When an agent was last seen: its last MCP request, else its last token. */
export function lastSeen(agent: { last_call_at: string | null; last_token_at: string | null }): string | null {
  return agent.last_call_at ?? agent.last_token_at ?? null;
}

/** "12 allowed · 3 denied · 1 held" for the last 24 hours; "No calls in 24 h" when all zero. */
export function callCountsLabel(counts: { allowed: number; denied: number; held: number } | null | undefined): string {
  if (!counts || counts.allowed + counts.denied + counts.held === 0) return "No calls in 24 h";
  const parts = [`${counts.allowed.toLocaleString("en-US")} allowed`, `${counts.denied.toLocaleString("en-US")} denied`];
  if (counts.held > 0) parts.push(`${counts.held.toLocaleString("en-US")} held`);
  return parts.join(" · ");
}

/** Splits a comma or newline separated list of groups: trimmed, deduped, empties dropped. */
export function parseGroups(raw: string): string[] {
  const out: string[] = [];
  for (const part of raw.split(/[,\n]/)) {
    const g = part.trim();
    if (g && !out.includes(g)) out.push(g);
  }
  return out;
}

/** The comma list with slug added, or taken out when it was there. */
export function toggleGroup(raw: string, slug: string): string {
  const groups = parseGroups(raw);
  const next = groups.includes(slug) ? groups.filter((g) => g !== slug) : [...groups, slug];
  return next.join(", ");
}

/**
 * The groups that name no group of the workspace, in the order given. `kept`
 * are groups the agent already has: an edit may leave them as they are even
 * when the workspace has no such group (a config file can set groups the
 * dashboard has not created), so only groups being added are checked.
 */
export function unknownGroups(groups: readonly string[], known: readonly string[], kept: readonly string[] = []): string[] {
  return groups.filter((g) => !known.includes(g) && !kept.includes(g));
}

/** Tools that act on the fictional sample company's data (CPR-16). */
export const SAMPLE_TOOLS: readonly string[] = ["lookup_user", "reset_password"];

/** How long until an MCP key expires, in days, rounded down; negative once expired. */
export function daysLeft(expiresAt: string, now: Date = new Date()): number {
  return Math.floor((new Date(expiresAt).getTime() - now.getTime()) / 86_400_000);
}

type JsonSchemaProp = {
  type?: string | string[];
  description?: string;
  minimum?: number;
  maximum?: number;
  minLength?: number;
  maxLength?: number;
  pattern?: string;
  enum?: unknown[];
};
type JsonSchemaObject = { properties?: Record<string, JsonSchemaProp>; required?: string[] };

export type SchemaField = { name: string; type: string; required: boolean; rules: string };

function asObjectSchema(schema: unknown): JsonSchemaObject {
  return schema && typeof schema === "object" ? (schema as JsonSchemaObject) : {};
}

/** A tool's arguments as rows: name, type, required, and its limits in words. */
export function schemaFields(schema: unknown): SchemaField[] {
  const { properties = {}, required = [] } = asObjectSchema(schema);
  return Object.entries(properties).map(([name, prop]) => {
    const rules: string[] = [];
    if (prop.enum) rules.push(`one of ${prop.enum.map((v) => JSON.stringify(v)).join(", ")}`);
    if (prop.minimum !== undefined && prop.maximum !== undefined) rules.push(`${prop.minimum} to ${prop.maximum}`);
    else if (prop.minimum !== undefined) rules.push(`at least ${prop.minimum}`);
    else if (prop.maximum !== undefined) rules.push(`at most ${prop.maximum}`);
    if (prop.maxLength !== undefined) rules.push(`up to ${prop.maxLength} characters`);
    if (prop.pattern) rules.push(`matches ${prop.pattern}`);
    return {
      name,
      type: Array.isArray(prop.type) ? prop.type.join(" | ") : (prop.type ?? "any"),
      required: required.includes(name),
      rules: rules.join(", "),
    };
  });
}

const EXAMPLE_VALUES: Record<string, unknown> = {
  query: "refund policy",
  limit: 5,
  chunk_id: "c_1",
  email: "dana.lee@acme.example",
  reason: "Locked out after a phone change",
};

/** Example arguments for a tool: its required fields, with plausible values. */
export function exampleArgs(schema: unknown): Record<string, unknown> {
  const { properties = {}, required = [] } = asObjectSchema(schema);
  const out: Record<string, unknown> = {};
  for (const name of required) {
    const prop = properties[name] ?? {};
    if (name in EXAMPLE_VALUES) out[name] = EXAMPLE_VALUES[name];
    else if (prop.enum?.length) out[name] = prop.enum[0];
    else {
      const type = Array.isArray(prop.type) ? prop.type[0] : prop.type;
      out[name] =
        type === "integer" || type === "number" ? (prop.minimum ?? 1) : type === "boolean" ? false : type === "array" ? [] : type === "object" ? {} : "…";
    }
  }
  return out;
}

/** The tools/call request an agent would send for this tool. */
export function exampleCall(tool: string, schema: unknown): string {
  return JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call", params: { name: tool, arguments: exampleArgs(schema) } }, null, 2);
}

/**
 * Why a grant cell can't be changed, or null when it can. A tool that is
 * missing from this gateway or turned off can't be granted (an existing
 * grant can still be removed).
 */
export function grantBlockedReason(
  tool: { available: boolean; enabled: boolean },
  granted: boolean,
  canAdmin: boolean,
): string | null {
  if (!canAdmin) return "Changing grants needs the admin role";
  if (granted) return null;
  if (!tool.available) return "This gateway doesn't implement this tool";
  if (!tool.enabled) return "This tool is turned off for every workspace";
  return null;
}
