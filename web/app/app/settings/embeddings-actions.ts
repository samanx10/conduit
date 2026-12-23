"use server";

import { revalidatePath } from "next/cache";

import type { ActionState } from "@/lib/action-state";
import { apiDelete, apiGet, apiPut } from "@/lib/api";
import { type EmbeddingsStatus, parseEmbeddingsForm } from "@/lib/embeddings-format";
import { requireUser } from "@/lib/session";
import { roleAtLeast } from "@/lib/workspace-role";

/**
 * Settings → Search embeddings (Phase 8 W5, ADR-009). The gateway re-checks
 * the admin role, the provider consent and the key; these checks only give a
 * clear message first.
 */

const SETTINGS = "/app/settings";

async function adminGate(): Promise<string | null> {
  const user = await requireUser(SETTINGS);
  if (user.isDemo) return "The demo workspace is read-only.";
  if (!user.workspaceId) return "Finish setting up your workspace first.";
  if (!roleAtLeast(user.workspaceRole, "admin")) return "Only admins can change this.";
  return null;
}

/** Switch, cancel or retry: the gateway decides which from the space chosen. */
export async function changeEmbeddings(_prev: ActionState, form: FormData): Promise<ActionState> {
  const denied = await adminGate();
  if (denied) return { error: denied };
  // The current spaces and key, so the form is checked against what the gateway has now.
  const status = await apiGet<EmbeddingsStatus>("/v1/settings/embeddings");
  if (!status.ok) return { error: status.error };
  const get = (name: string) => {
    const v = form.get(name);
    return typeof v === "string" ? v : null;
  };
  const parsed = parseEmbeddingsForm(get, status.data.spaces, status.data.key);
  if (!parsed.ok) return { error: parsed.error };
  const res = await apiPut<EmbeddingsStatus>("/v1/settings/embeddings", parsed.value);
  if (!res.ok) return { error: res.error };
  revalidatePath(SETTINGS);
  return { error: null };
}

/** Removes the workspace's embeddings key; refused (409) while a space uses it. */
export async function removeEmbeddingsKey(): Promise<ActionState> {
  const denied = await adminGate();
  if (denied) return { error: denied };
  const res = await apiDelete("/v1/settings/embeddings/key");
  if (!res.ok) return { error: res.error };
  revalidatePath(SETTINGS);
  return { error: null };
}
