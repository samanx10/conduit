"use server";

import { revalidatePath } from "next/cache";

import type { ActionState } from "@/lib/action-state";
import { apiDelete, apiPost } from "@/lib/api";

/** Create-agent state: the secret is in here exactly once, right after creation. */
export type CreateAgentState = ActionState & {
  created: { id: string; name: string; clientId: string; secret: string } | null;
};

type CreatedAgent = { agent: { id: string; name: string; client_id: string }; client_secret: string };

export async function createAgent(_prev: CreateAgentState, form: FormData): Promise<CreateAgentState> {
  const name = String(form.get("name") ?? "").trim();
  if (!name) return { error: "Give the agent a name.", created: null };
  if (name.length > 80) return { error: "Keep the name under 80 characters.", created: null };
  const result = await apiPost<CreatedAgent>("/v1/agents", { name });
  if (!result.ok) return { error: actionError(result.status, result.error), created: null };
  revalidatePath("/app/agents");
  revalidatePath("/app/grants");
  const { agent, client_secret } = result.data;
  return { error: null, created: { id: agent.id, name: agent.name, clientId: agent.client_id, secret: client_secret } };
}

export async function revokeAgent(_prev: ActionState, form: FormData): Promise<ActionState> {
  const id = String(form.get("agent_id") ?? "");
  if (!id) return { error: "Missing agent." };
  const result = await apiPost(`/v1/agents/${encodeURIComponent(id)}/revoke`);
  if (!result.ok) return { error: actionError(result.status, result.error) };
  revalidatePath("/app/agents");
  revalidatePath("/app/grants");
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
  revalidatePath("/app/grants");
  revalidatePath("/app/agents");
  return { error: null };
}

function actionError(status: number | null, error: string): string {
  if (status === 401) return "Your session expired. Sign in again.";
  if (status === null) return "The gateway is not reachable. Try again.";
  return error;
}
