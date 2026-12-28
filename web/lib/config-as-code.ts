// Config as code in the dashboard (Phase 10, ADR-011): what the gateway's
// "managed" field means in words, and the workspace export as the file the
// CLI writes. Pure, so it runs under `node --test`.

import { Document, isMap, isScalar, isSeq, visit } from "yaml";

/** Where an applied file came from, as the CLI reported it. Every field is optional. */
export type ManagedSource = {
  repo?: string;
  path?: string;
  commit?: string;
  dirty?: boolean;
};

/**
 * The `managed` field of an agent or approval policy: null when the dashboard
 * owns it. `drift` names the fields changed here since the last apply; it is
 * empty, never null, when the resource matches the file.
 */
export type Managed = {
  key: string;
  source: ManagedSource | null;
  applied_at: string;
  drift: string[];
};

/** `GET /v1/config/export` (gateway/internal/manifest/export.go). No secrets. */
export type ConfigManifest = {
  version: number;
  source?: ManagedSource;
  /** Sent only to someone who may see server URLs, and only when there are servers. */
  servers?: Record<string, ServerDoc>;
  agents: Record<string, AgentDoc>;
  policies: PolicyDoc[];
};

/** `adopt` names the dashboard agent a key takes over; the export sets it where agents share a name. */
type AgentDoc = { adopt?: string; name?: string; description?: string; grants: string[]; groups?: string[] };

type ServerDoc = { name?: string; url: string; auth?: { kind: string; header?: string }; read_only?: string[] };

type PolicyDoc = {
  tool: string;
  agent?: string;
  mode: string;
  ttl_seconds?: number;
  require_distinct_from_creator?: boolean;
};

/** The JSON Schema of conduit.yaml, for editors that read the modeline. */
export const CONDUIT_SCHEMA_URL = "https://raw.githubusercontent.com/samanx10/conduit/main/schemas/conduit.schema.json";

/** The export's last header line, the CLI's exportAdvice: what to do next. */
const EXPORT_ADVICE =
  "# Review it, then run conduit plan: it shows adopt for what the dashboard made or changed, and no other change.";

/** What the next apply does to a resource edited here (contract rule 8). */
export const NEXT_APPLY = "The next apply puts back the file's values.";

/** What the next apply does to a managed agent revoked or rule removed here: the file still lists it. */
export const REMOVED_HERE = "Remove it from the file too, or the next apply creates it again.";

// The gateway's field names, as a person reads them. An agent's drift
// compares name, description, grants and groups; a policy's the rest of its
// settings (approvals.PolicySpecFields).
const FIELD_WORDS: Record<string, string> = {
  name: "name",
  description: "description",
  grants: "grants",
  groups: "document groups",
  mode: "rule",
  ttl_seconds: "wait time",
  require_distinct_from_creator: "second approver",
};

/** A drifted field in plain words; an unknown one as the gateway named it, underscores as spaces. */
export function driftFieldLabel(field: string): string {
  return FIELD_WORDS[field] ?? field.replaceAll("_", " ");
}

/**
 * `Changed here since the last apply: grants, document groups. The next
 * apply puts back the file's values.` Null when nothing drifted.
 */
export function driftNotice(drift: readonly string[] | null | undefined): string | null {
  if (!drift?.length) return null;
  return `Changed here since the last apply: ${drift.map(driftFieldLabel).join(", ")}. ${NEXT_APPLY}`;
}

/**
 * The badge's accessible name: `Triage bot is managed in code. Details`, or
 * `… and was changed here since the last apply. Details` when it drifted.
 * The subject may start lowercase ("the reset_password rule"); the name is a
 * sentence, so its first letter is raised.
 */
export function managedBadgeLabel(subject: string, drifted: boolean): string {
  const sentence = subject.charAt(0).toUpperCase() + subject.slice(1);
  return `${sentence} is managed in code${drifted ? " and was changed here since the last apply" : ""}. Details`;
}

/**
 * Settings → Export as YAML, refused: the gateway's own sentence when it sent
 * one (with a full stop), else the status and what to do.
 */
export function exportErrorMessage(status: number, detail: string | null | undefined): string {
  const said = detail?.trim();
  if (!said) return `Could not export (${String(status)}). Try again.`;
  return /[.?!]$/.test(said) ? said : `${said}.`;
}

/** True when a managed resource was changed here since the last apply. */
export function hasDrift(managed: Managed | null | undefined): boolean {
  return Boolean(managed?.drift.length);
}

/** `4f2c1ab`: a commit as people quote it. Null without one. */
export function shortCommit(commit: string | undefined): string | null {
  return commit ? commit.slice(0, 7) : null;
}

/**
 * Where the file lives, for the badge: `github.com/acme/agents · conduit.yaml`,
 * either half alone when the other is missing, or null when the CLI sent no
 * source (`--no-source`).
 */
export function sourceLabel(source: ManagedSource | null | undefined): string | null {
  const parts = [source?.repo, source?.path].filter((p): p is string => Boolean(p));
  return parts.length ? parts.join(" · ") : null;
}

/**
 * The Settings line: `Managed in code: 2 of 5 agents, 1 of 3 approval rules.
 * 1 changed here since the last apply.` Revoked agents are left out by the caller.
 */
export function managedSummary(
  agents: readonly { managed: Managed | null }[],
  rules: readonly { managed: Managed | null }[],
): string {
  const managed = [...agents, ...rules].filter((r) => r.managed);
  if (managed.length === 0) return "Nothing in this workspace is managed in code yet.";
  const count = (rows: readonly { managed: Managed | null }[], one: string, many: string) =>
    `${rows.filter((r) => r.managed).length} of ${rows.length} ${rows.length === 1 ? one : many}`;
  const drifted = managed.filter((r) => hasDrift(r.managed)).length;
  const line = `Managed in code: ${count(agents, "agent", "agents")}, ${count(rules, "approval rule", "approval rules")}.`;
  return drifted ? `${line} ${drifted} changed here since the last apply.` : line;
}

/**
 * The export as the file people keep in their repo: byte for byte what the
 * CLI's `conduit export` writes (gateway/cmd/conduit/export.go). The schema
 * modeline and, with `exportedOn`, two comment lines first; then version,
 * agents by key and policies, each field in the CLI's order (`adopt` first, where
 * the gateway wrote one for agents that share a name), with a blank line between
 * top-level keys, between servers and between agents. Empty optional fields are left out, and so
 * is `source`: git fills it in on apply.
 */
export function manifestToYaml(manifest: ConfigManifest, exportedOn?: Date): string {
  const servers: Record<string, ServerDoc> = {};
  for (const key of Object.keys(manifest.servers ?? {}).sort()) {
    const s = manifest.servers![key];
    servers[key] = {
      ...(s.name ? { name: s.name } : {}),
      url: s.url,
      ...(s.auth ? { auth: { kind: s.auth.kind, ...(s.auth.header ? { header: s.auth.header } : {}) } } : {}),
      ...(s.read_only ? { read_only: [...s.read_only] } : {}),
    };
  }
  const agents: Record<string, AgentDoc> = {};
  for (const key of Object.keys(manifest.agents ?? {}).sort()) {
    const a = manifest.agents[key];
    agents[key] = {
      ...(a.adopt ? { adopt: a.adopt } : {}),
      ...(a.name ? { name: a.name } : {}),
      ...(a.description ? { description: a.description } : {}),
      grants: [...(a.grants ?? [])],
      ...(a.groups?.length ? { groups: [...a.groups] } : {}),
    };
  }
  const policies = (manifest.policies ?? []).map(
    (p): PolicyDoc => ({
      tool: p.tool,
      ...(p.agent ? { agent: p.agent } : {}),
      mode: p.mode,
      ...(p.ttl_seconds != null ? { ttl_seconds: p.ttl_seconds } : {}),
      ...(p.require_distinct_from_creator ? { require_distinct_from_creator: true } : {}),
    }),
  );
  const doc = new Document({
    version: manifest.version ?? 1,
    ...(Object.keys(servers).length ? { servers } : {}),
    agents,
    policies,
  });
  // Lists of names stay on one line ([search_documents, get_passage]), as in
  // the guide.
  visit(doc, {
    Pair(_, pair) {
      if (!isScalar(pair.key)) return;
      const key = pair.key.value;
      if ((key === "grants" || key === "groups" || key === "read_only") && isSeq(pair.value)) pair.value.flow = true;
      if (key === "auth" && isMap(pair.value)) pair.value.flow = true;
    },
  });
  const header = [`# yaml-language-server: $schema=${CONDUIT_SCHEMA_URL}`];
  if (exportedOn) {
    header.push(`# Exported from the dashboard on ${exportedOn.toISOString().slice(0, 10)}.`, EXPORT_ADVICE);
  }
  // lineWidth 0: a long description or list is never folded.
  return `${header.join("\n")}\n${spaceOut(doc.toString({ lineWidth: 0, flowCollectionPadding: false }))}`;
}

/**
 * A blank line before each top-level key after the first, and between servers
 * and between agents, so a long file reads as blocks (the CLI's spaceOut).
 */
function spaceOut(text: string): string {
  let section = "";
  let previous = "";
  return text
    .split("\n")
    .map((line, i) => {
      const first = /^[a-z_]+:/.test(previous);
      previous = line;
      if (/^[a-z_]+:/.test(line)) {
        section = line.slice(0, line.indexOf(":"));
        return i > 0 ? `\n${line}` : line;
      }
      const entry = (section === "agents" || section === "servers") && /^ {2}[a-z0-9][a-z0-9-]*:/.test(line);
      return entry && !first ? `\n${line}` : line;
    })
    .join("\n");
}

/** The CLI quick start for the Settings page, against this workspace's gateway. */
export function cliQuickStart(gatewayUrl: string): string {
  const base = gatewayUrl.replace(/\/+$/, "");
  return [
    "go install github.com/samanx10/conduit/gateway/cmd/conduit@main",
    "",
    `export CONDUIT_API_URL=${base}`,
    "export CONDUIT_API_KEY=cdk_...   # an admin key from Settings → API keys",
    "",
    "conduit export -o conduit.yaml   # start from this workspace",
    "conduit plan                     # what would change",
    "conduit apply                    # apply it, after a yes",
  ].join("\n");
}
