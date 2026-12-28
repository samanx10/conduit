"use server";

import { revalidatePath } from "next/cache";
import { redirect } from "next/navigation";

import type { ActionState } from "@/lib/action-state";
import { apiDelete, apiPatch, apiPost, type ApiResult } from "@/lib/api";
import { beginConnection } from "@/lib/connection-oauth";
import type { Synced, UpstreamDetail } from "@/lib/upstreams";

/**
 * Server actions for a workspace's MCP servers. The gateway decides every one
 * (role, tenant, address, review); these shape the request. A credential
 * passes through once and the gateway seals it: nothing here reads it back.
 */

export type Outcome = { ok: true; synced?: Synced } | { ok: false; error: string; code?: string | null };

export type Auth = { kind: "none" | "oauth" } | { kind: "header"; header: string; value: string };

const path = (id: string) => `/v1/upstreams/${encodeURIComponent(id)}`;

function revalidate() {
  revalidatePath("/app/tools", "layout");
  revalidatePath("/app/grants");
  revalidatePath("/app/agents");
}

function failure(result: Extract<ApiResult<unknown>, { ok: false }>): Extract<Outcome, { ok: false }> {
  if (result.status === 401) return { ok: false, error: "Your session expired. Sign in again." };
  if (result.status === null) return { ok: false, error: "The gateway did not answer. Reload to see whether it saved, then try again." };
  return { ok: false, error: result.error, code: result.code };
}

/** Connects a server and, on success, opens it so its tools can be reviewed. */
export async function addServer(input: { slug: string; name: string; url: string; auth: Auth }): Promise<Outcome> {
  const result = await apiPost<UpstreamDetail>("/v1/upstreams", input);
  if (!result.ok) return failure(result);
  revalidate();
  redirect(`/app/tools/${encodeURIComponent(result.data.upstream.id)}`);
}

export async function updateServer(id: string, patch: { name?: string; url?: string; auth?: Auth; enabled?: boolean }): Promise<Outcome> {
  const result = await apiPatch<UpstreamDetail>(path(id), patch);
  if (!result.ok) return failure(result);
  revalidate();
  return { ok: true };
}

export async function syncServer(id: string): Promise<Outcome> {
  const result = await apiPost<UpstreamDetail>(`${path(id)}/sync`);
  if (!result.ok) return failure(result);
  revalidate();
  return { ok: true, synced: result.data.sync };
}

export async function reviewTools(id: string, tools: { name: string; spec_hash: string; risk: "low" | "high" }[]): Promise<Outcome> {
  const result = await apiPost<UpstreamDetail>(`${path(id)}/review`, { tools });
  if (!result.ok) {
    if (result.code === "TOOL_CHANGED") revalidate();
    return failure(result);
  }
  revalidate();
  return { ok: true };
}

export async function removeServer(id: string): Promise<Outcome> {
  const result = await apiDelete(path(id));
  if (!result.ok) return failure(result);
  revalidate();
  redirect("/app/tools");
}

export async function unmanageServer(_prev: ActionState, form: FormData): Promise<ActionState> {
  const result = await apiDelete<UpstreamDetail>(`${path(String(form.get("id") ?? ""))}/managed`);
  if (!result.ok) return { error: failure(result).error };
  revalidate();
  return { error: null };
}

export async function startUpstreamSignIn(id: string, clientId: string, clientSecret: string): Promise<{ error: string }> {
  return beginConnection("upstream", `${path(id)}/oauth/start`, {
    client_id: clientId.trim() || undefined,
    client_secret: clientSecret || undefined,
  });
}
