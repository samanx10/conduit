"use server";

import { revalidatePath } from "next/cache";

import type { ActionState } from "@/lib/action-state";
import { apiPost } from "@/lib/api";

/**
 * Approve or reject one held call (ReviewControls). The gateway decides exactly once: a
 * second click, or a second person, gets "already approved" back. Only an optional reason
 * is sent; an approval always runs the arguments the agent sent, never anything from here.
 */
export async function decideHeldCall(_prev: ActionState, form: FormData): Promise<ActionState> {
  const callId = String(form.get("call_id") ?? "");
  const decision = String(form.get("decision") ?? "");
  const reason = String(form.get("reason") ?? "").trim();
  if (!/^[0-9a-f-]{36}$/i.test(callId)) return { error: "Missing call." };
  if (decision !== "approved" && decision !== "rejected") return { error: "Pick approve or reject." };
  if (reason.length > 500) return { error: "Keep the reason under 500 characters." };

  const verb = decision === "approved" ? "approve" : "reject";
  const result = await apiPost(`/v1/approvals/${callId}/${verb}`, reason ? { reason } : {});
  revalidatePath("/app/approvals");
  revalidatePath("/app");
  if (!result.ok) {
    if (result.status === 401) return { error: "Your session expired. Sign in again." };
    if (result.status === null) return { error: "The gateway is not reachable. Try again." };
    return { error: result.error };
  }
  return { error: null };
}
