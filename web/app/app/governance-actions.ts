"use server";

import { revalidatePath } from "next/cache";

import type { ActionState } from "@/lib/action-state";
import { apiDelete, apiGet, apiPatch, apiPost, apiPut } from "@/lib/api";
import type { AgentRow, Connect, McpKeyRow } from "@/lib/governance";
import { unknownGroups } from "@/lib/governance-format";
import { getCurrentUser } from "@/lib/session";
import { listGroups } from "@/lib/workspace-db";

/**
 * Server actions for agents and grants. The gateway decides every one of
 * them (role, tenant, validation); these only shape the request and turn its
 * refusal into a sentence. Secrets pass through once and are never stored
 * here: the gateway keeps hashes, the browser keeps them only while the
 * secret dialog is open.
 */

export type Result<T> = { ok: true; data: T } | { ok: false; error: string };

export type NewMcpKey = { key: string; id: string; name: string; last4: string; expires_at: string };

export type CreatedAgent = {
  agent: AgentRow;
  clientSecret: string;
  mcpKey: NewMcpKey | null;
  mcpKeyError: string | null;
  connect: Connect;
};

export type CreateAgentInput = {
  preset: string;
  name?: string;
  description?: string;
  grants?: string[];
  groups?: string[];
  samplePeople?: boolean;
  mcpKey?: boolean;
};

/**
 * An agent's groups must be the workspace's groups (Settings → Groups): a
 * typo would otherwise give it an ACL nobody can see documents under. An edit
 * only checks the groups it adds (`kept` are the agent's current ones), so an
 * agent whose config file set a group the workspace has not created can
 * still be renamed here.
 */
async function checkGroups(groups: string[] | undefined, kept: readonly string[] = []): Promise<string | null> {
  if (!groups?.length) return null;
  const user = await getCurrentUser();
  if (!user?.workspaceId || user.isDemo) return null; // the gateway refuses these anyway
  const known = (await listGroups(user.workspaceId)).map((g) => g.slug);
  const unknown = unknownGroups(groups, known, kept);
  if (unknown.length === 0) return null;
  const list = unknown.map((g) => `"${g}"`).join(", ");
  return `This workspace has no group ${list}. Create it in Settings → Groups first, or pick one of the groups listed.`;
}

function revalidate() {
  revalidatePath("/app/agents");
  revalidatePath("/app/grants");
}

export async function createAgent(input: CreateAgentInput): Promise<Result<CreatedAgent>> {
  const name = input.name?.trim();
  if (name && name.length > 80) return { ok: false, error: "Keep the name under 80 characters." };
  const badGroups = await checkGroups(input.groups);
  if (badGroups) return { ok: false, error: badGroups };
  const body: Record<string, unknown> = { preset: input.preset, mcp_key: Boolean(input.mcpKey) };
  if (name) body.name = name;
  if (input.description?.trim()) body.description = input.description.trim();
  if (input.grants) body.grants = input.grants;
  if (input.groups?.length) body.groups = input.groups;
  if (input.samplePeople !== undefined) body.sample_people = input.samplePeople;
  const result = await apiPost<{
    agent: AgentRow;
    client_secret: string;
    mcp_key?: NewMcpKey;
    mcp_key_error?: string;
    connect: Connect;
  }>("/v1/agents", body);
  if (!result.ok) return { ok: false, error: actionError(result.status, result.error) };
  revalidate();
  const d = result.data;
  return {
    ok: true,
    data: { agent: d.agent, clientSecret: d.client_secret, mcpKey: d.mcp_key ?? null, mcpKeyError: d.mcp_key_error ?? null, connect: d.connect },
  };
}

export type RotatedSecret = { agent: AgentRow; clientSecret: string; oldSecretValidUntil: string | null; connect: Connect };

export async function rotateSecret(agentId: string, keepOldSeconds?: number): Promise<Result<RotatedSecret>> {
  if (!agentId) return { ok: false, error: "Missing agent." };
  const result = await apiPost<{ agent: AgentRow; client_secret: string; old_secret_valid_until: string | null; connect: Connect }>(
    `/v1/agents/${encodeURIComponent(agentId)}/rotate-secret`,
    keepOldSeconds === undefined ? {} : { keep_old_seconds: keepOldSeconds },
  );
  if (!result.ok) return { ok: false, error: actionError(result.status, result.error) };
  revalidate();
  const d = result.data;
  return { ok: true, data: { agent: d.agent, clientSecret: d.client_secret, oldSecretValidUntil: d.old_secret_valid_until, connect: d.connect } };
}

export async function updateAgent(
  agentId: string,
  patch: { name?: string; description?: string; groups?: string[] },
): Promise<Result<AgentRow>> {
  if (!agentId) return { ok: false, error: "Missing agent." };
  if (patch.name !== undefined && !patch.name.trim()) return { ok: false, error: "Give the agent a name." };
  let kept: string[] = [];
  if (patch.groups?.length) {
    const current = await apiGet<{ agent: AgentRow }>(`/v1/agents/${encodeURIComponent(agentId)}`);
    if (current.ok) kept = current.data.agent.groups;
  }
  const badGroups = await checkGroups(patch.groups, kept);
  if (badGroups) return { ok: false, error: badGroups };
  const result = await apiPatch<{ agent: AgentRow }>(`/v1/agents/${encodeURIComponent(agentId)}`, patch);
  if (!result.ok) return { ok: false, error: actionError(result.status, result.error) };
  revalidate();
  return { ok: true, data: result.data.agent };
}

export async function listAgentMcpKeys(agentId: string): Promise<Result<McpKeyRow[]>> {
  const result = await apiGet<{ keys: McpKeyRow[] }>(`/v1/agents/${encodeURIComponent(agentId)}/mcp-keys`);
  if (!result.ok) return { ok: false, error: actionError(result.status, result.error) };
  return { ok: true, data: result.data.keys };
}

export async function createMcpKey(
  agentId: string,
  input: { name?: string; days?: number },
): Promise<Result<{ mcpKey: NewMcpKey; connect: Connect }>> {
  const body: Record<string, unknown> = {};
  if (input.name?.trim()) body.name = input.name.trim();
  if (input.days) body.days = input.days;
  const result = await apiPost<{ mcp_key: NewMcpKey; connect: Connect }>(`/v1/agents/${encodeURIComponent(agentId)}/mcp-keys`, body);
  if (!result.ok) return { ok: false, error: actionError(result.status, result.error) };
  revalidate();
  return { ok: true, data: { mcpKey: result.data.mcp_key, connect: result.data.connect } };
}

export async function revokeMcpKey(agentId: string, keyId: string): Promise<Result<McpKeyRow>> {
  const result = await apiPost<{ key: McpKeyRow }>(
    `/v1/agents/${encodeURIComponent(agentId)}/mcp-keys/${encodeURIComponent(keyId)}/revoke`,
  );
  if (!result.ok) return { ok: false, error: actionError(result.status, result.error) };
  revalidate();
  return { ok: true, data: result.data.key };
}

export type TestStep = { step: string; ok: boolean; detail: string };
export type ConnectionTest = {
  ok: boolean;
  revoked: boolean;
  no_grants: boolean;
  tools: string[];
  steps: TestStep[];
  trace_id?: string;
  audit_path?: string;
};

/**
 * Test connection (audit CPR-24): the gateway checks the secret when one is
 * given, issues a token, lists the tools through /mcp and, when asked and
 * granted, runs one audited search_documents("hello").
 */
export async function testConnection(
  agentId: string,
  input: { clientSecret?: string; search?: boolean },
): Promise<Result<ConnectionTest>> {
  const body: Record<string, unknown> = { search: Boolean(input.search) };
  if (input.clientSecret) body.client_secret = input.clientSecret;
  const result = await apiPost<ConnectionTest>(`/v1/agents/${encodeURIComponent(agentId)}/test`, body);
  if (!result.ok) return { ok: false, error: actionError(result.status, result.error) };
  return { ok: true, data: result.data };
}

export async function revokeAgent(_prev: ActionState, form: FormData): Promise<ActionState> {
  const id = String(form.get("agent_id") ?? "");
  if (!id) return { error: "Missing agent." };
  const result = await apiPost(`/v1/agents/${encodeURIComponent(id)}/revoke`);
  if (!result.ok) return { error: actionError(result.status, result.error) };
  revalidate();
  return { error: null };
}

/**
 * "Stop managing in code" (admin): the dashboard owns the agent again. Its
 * settings stay as they are; the gateway clears the marker and logs it.
 */
export async function unmanageAgent(_prev: ActionState, form: FormData): Promise<ActionState> {
  const id = String(form.get("agent_id") ?? "");
  if (!id) return { error: "Missing agent." };
  const result = await apiDelete(`/v1/agents/${encodeURIComponent(id)}/managed`);
  if (!result.ok) return { error: actionError(result.status, result.error) };
  revalidate();
  revalidatePath("/app/approvals");
  revalidatePath("/app/settings");
  return { error: null };
}

/** Grant or remove one tool for one agent. `op` is the state the admin wants. */
export async function setGrant(_prev: ActionState, form: FormData): Promise<ActionState> {
  const agentId = String(form.get("agent_id") ?? "");
  const tool = String(form.get("tool") ?? "");
  const op = String(form.get("op") ?? "");
  if (!agentId || !tool || (op !== "grant" && op !== "revoke")) return { error: "Bad request." };
  const result =
    op === "grant"
      ? await apiPost("/v1/grants", { agent_id: agentId, tool })
      : await apiDelete(`/v1/grants?agent_id=${encodeURIComponent(agentId)}&tool=${encodeURIComponent(tool)}`);
  if (!result.ok) return { error: actionError(result.status, result.error) };
  revalidate();
  return { error: null };
}

export type GrantChange = { agent_id: string; tool: string; grant: boolean };

/** Many cells of the Grants matrix at once (a row or a column), all or nothing. */
export async function batchGrants(changes: GrantChange[]): Promise<Result<{ changed: number }>> {
  if (changes.length === 0) return { ok: true, data: { changed: 0 } };
  const result = await apiPost<{ changed: unknown[] }>("/v1/grants/batch", { changes });
  if (!result.ok) return { ok: false, error: actionError(result.status, result.error) };
  revalidate();
  return { ok: true, data: { changed: result.data.changed.length } };
}

/** An agent's grants become exactly `tools`. */
export async function setAgentGrants(agentId: string, tools: string[]): Promise<Result<{ added: string[]; removed: string[] }>> {
  const result = await apiPut<{ added: string[]; removed: string[] }>(`/v1/agents/${encodeURIComponent(agentId)}/grants`, { tools });
  if (!result.ok) return { ok: false, error: actionError(result.status, result.error) };
  revalidate();
  return { ok: true, data: result.data };
}

/** Settings → Sample data: add the sample company's people, or remove them. */
export async function setSampleDirectory(_prev: ActionState, form: FormData): Promise<ActionState> {
  const op = String(form.get("op") ?? "");
  if (op !== "add" && op !== "remove") return { error: "Bad request." };
  const result = op === "add" ? await apiPost("/v1/sample-directory") : await apiDelete("/v1/sample-directory");
  if (!result.ok) return { error: actionError(result.status, result.error) };
  revalidatePath("/app/settings");
  return { error: null };
}

function actionError(status: number | null, error: string): string {
  if (status === 401) return "Your session expired. Sign in again.";
  if (status === null) return "The gateway is not reachable. Try again.";
  return error;
}
