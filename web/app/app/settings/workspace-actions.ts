"use server";

import { headers } from "next/headers";
import { revalidatePath } from "next/cache";
import { redirect } from "next/navigation";

import type { ActionState } from "@/lib/action-state";
import { apiDelete, apiPost, apiPut } from "@/lib/api";
import { auth } from "@/lib/auth";
import { parseWorkspaceName } from "@/lib/members";
import { type CurrentUser, requireUser } from "@/lib/session";
import { renameWorkspace } from "@/lib/workspace-changes";
import type { ApiKeyRow, ApiKeyScope } from "@/lib/workspace-format";
import { roleAtLeast, type WorkspaceRole } from "@/lib/workspace-role";

/**
 * Settings → Workspace and API keys (Phase 8 W1 items 6-7). The gateway
 * re-checks every role; these checks only give a clear message first.
 */

const SETTINGS = "/app/settings";

type Gate = { ok: false; error: string } | { ok: true; user: CurrentUser & { workspaceId: string } };

async function workspaceFor(min: WorkspaceRole): Promise<Gate> {
  const user = await requireUser(SETTINGS);
  if (user.isDemo) return { ok: false, error: "The demo workspace is read-only." };
  if (!user.workspaceId) return { ok: false, error: "Finish setting up your workspace first." };
  if (!roleAtLeast(user.workspaceRole, min)) {
    return { ok: false, error: min === "owner" ? "Only the workspace owner can do this." : "Only admins can change this." };
  }
  return { ok: true, user: { ...user, workspaceId: user.workspaceId } };
}

export async function renameWorkspaceAction(_prev: ActionState, form: FormData): Promise<ActionState> {
  const w = await workspaceFor("admin");
  if (!w.ok) return { error: w.error };
  const parsed = parseWorkspaceName(form.get("name"));
  if (!parsed.ok) return { error: parsed.error };
  try {
    await renameWorkspace(w.user, w.user.workspaceId, w.user.workspaceName, parsed.value);
  } catch {
    return { error: "Couldn't rename the workspace. Try again." };
  }
  revalidatePath("/app", "layout");
  return { error: null };
}

export async function setSelfApproval(_prev: ActionState, form: FormData): Promise<ActionState> {
  const w = await workspaceFor("admin");
  if (!w.ok) return { error: w.error };
  const allow = form.get("allow_self_approval") === "on";
  const res = await apiPut("/v1/workspace/settings", { allow_self_approval: allow });
  if (!res.ok) return { error: res.error };
  revalidatePath(SETTINGS);
  return { error: null };
}

/**
 * The owner's Delete workspace. The gateway closes the tenant first (agents
 * and keys revoked, documents deleted, every route then 403), then the
 * organization goes, which ends everyone's membership. A retry after a
 * half-done delete finds the tenant already closed and finishes the rest.
 */
export async function deleteWorkspaceAction(_prev: ActionState, form: FormData): Promise<ActionState> {
  const w = await workspaceFor("owner");
  if (!w.ok) return { error: w.error };
  const typed = String(form.get("confirm") ?? "").trim();
  if (typed !== (w.user.workspaceName ?? w.user.workspaceId)) {
    return { error: `Type the workspace name, ${w.user.workspaceName ?? w.user.workspaceId}, to confirm.` };
  }
  const res = await apiDelete<unknown>("/v1/workspace", { confirm: w.user.workspaceId });
  if (!res.ok && !(res.status === 403 && res.code === "WORKSPACE_CLOSED")) return { error: res.error };
  try {
    await auth.api.deleteOrganization({ headers: await headers(), body: { organizationId: w.user.workspaceId } });
  } catch {
    return { error: "The workspace's data is deleted, but removing its members failed. Try again to finish." };
  }
  revalidatePath("/", "layout");
  redirect("/app");
}

export type CreatedKey = { key: string; row: ApiKeyRow } | null;
export type CreateKeyState = ActionState & { created: CreatedKey };

export async function createApiKey(_prev: CreateKeyState, form: FormData): Promise<CreateKeyState> {
  const w = await workspaceFor("admin");
  if (!w.ok) return { error: w.error, created: null };
  const name = String(form.get("name") ?? "").trim();
  if (!name || name.length > 80) return { error: "Name the key (up to 80 characters), e.g. after the script that uses it.", created: null };
  const scope = String(form.get("scope") ?? "") as ApiKeyScope;
  if (!["read", "write", "admin"].includes(scope)) return { error: "Pick a scope.", created: null };
  const expiry = String(form.get("expires") ?? "90");
  const days = expiry === "never" ? undefined : Number(expiry);
  if (days !== undefined && (!Number.isInteger(days) || days < 1 || days > 365)) return { error: "Pick an expiry.", created: null };
  const res = await apiPost<{ api_key: ApiKeyRow; key: string }>("/v1/settings/api-keys", {
    name,
    scope,
    ...(days === undefined ? {} : { expires_in_days: days }),
  });
  if (!res.ok) return { error: res.error, created: null };
  revalidatePath(SETTINGS);
  return { error: null, created: { key: res.data.key, row: res.data.api_key } };
}

export async function revokeApiKey(_prev: ActionState, form: FormData): Promise<ActionState> {
  const w = await workspaceFor("admin");
  if (!w.ok) return { error: w.error };
  const id = String(form.get("key") ?? "");
  if (!/^[0-9a-f-]{36}$/i.test(id)) return { error: "No such key." };
  const res = await apiPost(`/v1/settings/api-keys/${id}/revoke`);
  if (!res.ok) return { error: res.error };
  revalidatePath(SETTINGS);
  return { error: null };
}
