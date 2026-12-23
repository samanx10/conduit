/**
 * Types and pure formatting for the workspace's Overview, usage meter and
 * API keys. No imports, so the node test runner loads it as is.
 */

/** `GET /v1/workspace/overview`. */
export type Overview = {
  documents: { total: number; ready: number; processing: number; failed: number };
  agents: { active: number; revoked: number; called_24h: number };
  grants: number;
  calls_24h: Record<string, number>;
  first_call_at: string | null;
  first_decision_at: string | null;
  pending_approvals: number;
  recent: {
    id: number;
    agent_id: string;
    agent_name: string | null;
    tool: string;
    decision: string;
    created_at: string;
    call_id: string | null;
  }[];
};

export type Capped = { used: number; cap: number | null };

/** `GET /v1/workspace/usage`. */
export type Usage = {
  documents: Capped;
  bytes: Capped;
  agents: Capped;
  uploads_last_hour: number;
  upload_rate_per_hour: number | null;
  max_upload_bytes: number | null;
};

export type WorkspaceSettings = { allow_self_approval: boolean; closed_at: string | null };

export type ApiKeyScope = "read" | "write" | "admin";

/** One row of `GET /v1/settings/api-keys`: never the secret. */
export type ApiKeyRow = {
  id: string;
  name: string;
  scope: ApiKeyScope;
  last4: string;
  created_by: string;
  created_at: string;
  expires_at: string | null;
  last_used_at: string | null;
  revoked_at: string | null;
};

export const API_KEY_SCOPES: { value: ApiKeyScope; label: string; hint: string }[] = [
  { value: "read", label: "Read", hint: "Lists, search and answers. Changes nothing." },
  { value: "write", label: "Write", hint: "Also uploads documents, like a member." },
  { value: "admin", label: "Admin", hint: "Also manages agents, grants and the model key, like an admin." },
];

export type SetupStep = { id: string; title: string; done: boolean; detail: string; href: string; action: string };

/**
 * The Overview's "Get set up" checklist, ticked from live data (audit
 * CUX-21): documents ready, an agent, a grant, the first call through the
 * gateway, the first human decision on a held call.
 */
export function setupSteps(o: Overview): SetupStep[] {
  const decided = o.first_decision_at !== null;
  return [
    {
      id: "documents",
      title: "Add documents",
      done: o.documents.ready > 0,
      detail:
        o.documents.ready > 0
          ? `${o.documents.ready} ready to search.`
          : o.documents.processing > 0
            ? `${o.documents.processing} processing. This takes under a minute per file.`
            : "Upload files, or load the sample documents.",
      href: "/app/documents",
      action: "Open Documents",
    },
    {
      id: "agent",
      title: "Create an agent",
      done: o.agents.active > 0,
      detail: o.agents.active > 0 ? `${o.agents.active} active.` : "An agent is the identity your AI client connects as.",
      href: "/app/agents",
      action: "Open Agents",
    },
    {
      id: "grant",
      title: "Give it a tool",
      done: o.grants > 0,
      detail: o.grants > 0 ? `${o.grants} granted.` : "Agents can call only the tools you grant them.",
      href: "/app/grants",
      action: "Open Grants",
    },
    {
      id: "call",
      title: "Make the first call",
      done: o.first_call_at !== null,
      detail:
        o.first_call_at !== null
          ? "Calls are arriving and every one is logged."
          : "Connect your client with the agent's config and ask it something. This page updates when it arrives.",
      href: "/app/agents",
      action: "Get the config",
    },
    {
      id: "decision",
      title: "Decide a held call",
      done: decided,
      detail: decided
        ? "A person has approved or rejected a held call."
        : o.pending_approvals > 0
          ? `${o.pending_approvals} waiting for you.`
          : "Risky tools wait for a person. Grant one and call it to try.",
      href: "/app/approvals",
      action: "Open Approvals",
    },
  ];
}

/** "2 of 5 done". */
export function progressLabel(steps: SetupStep[]): string {
  const done = steps.filter((s) => s.done).length;
  return done === steps.length ? "All set" : `${done} of ${steps.length} done`;
}

/** Decision codes in the order the tiles show them, with plain labels. */
export const DECISION_TILES: { code: string; label: string }[] = [
  { code: "ALLOWED", label: "Allowed" },
  { code: "DENIED", label: "Denied" },
  { code: "PENDING_APPROVAL", label: "Held" },
  { code: "APPROVED", label: "Approved" },
  { code: "REJECTED", label: "Rejected" },
  { code: "RATE_LIMITED", label: "Rate limited" },
  { code: "INVALID_ARGS", label: "Bad arguments" },
  { code: "ERROR", label: "Errors" },
];

/** Tiles with a count, plus Allowed/Denied/Held always (zero is information too). */
export function decisionTiles(calls: Record<string, number>): { code: string; label: string; count: number }[] {
  const always = new Set(["ALLOWED", "DENIED", "PENDING_APPROVAL"]);
  return DECISION_TILES.filter((t) => always.has(t.code) || (calls[t.code] ?? 0) > 0).map((t) => ({ ...t, count: calls[t.code] ?? 0 }));
}

/** `12 MB of 1 GB`, `3 of 500`; null cap reads "no limit". */
export function usageLine(c: Capped, unit: "count" | "bytes"): string {
  const fmt = unit === "bytes" ? formatBytes : (n: number) => String(n);
  return c.cap === null ? `${fmt(c.used)} (no limit)` : `${fmt(c.used)} of ${fmt(c.cap)}`;
}

/** 0 to 1, for a meter; 0 without a cap. */
export function usageRatio(c: Capped): number {
  if (c.cap === null || c.cap <= 0) return 0;
  return Math.min(1, c.used / c.cap);
}

export function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  const units = ["KB", "MB", "GB", "TB"];
  let v = n / 1024;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v >= 10 || Number.isInteger(v) ? Math.round(v) : v.toFixed(1)} ${units[i]}`;
}

/** curl lines for a new key, shown once beside it. */
export function apiKeyExamples(gatewayUrl: string, key: string): { bash: string; pwsh: string } {
  const base = gatewayUrl.replace(/\/+$/, "");
  return {
    bash: `export CONDUIT_API_KEY='${key}'\ncurl -s ${base}/v1/agents -H "Authorization: Bearer $CONDUIT_API_KEY"`,
    pwsh: `$env:CONDUIT_API_KEY = '${key}'\nInvoke-RestMethod ${base}/v1/agents -Headers @{ Authorization = "Bearer $env:CONDUIT_API_KEY" }`,
  };
}
