"use server";

import { revalidatePath } from "next/cache";

import type { ActionState } from "@/lib/action-state";
import { apiDelete, apiPost, apiPut } from "@/lib/api";
import type { HeldCall } from "@/lib/approvals";
import { type HeldCallStatus, isCallId, isPolicyMode } from "@/lib/approvals-format";

/** What a decision did, for the toast: the call as the gateway left it. */
export type DecisionResult = {
  call_id: string;
  tool: string;
  status: HeldCallStatus;
  executed_at: string | null;
  error: string | null;
};

export type DecisionState = ActionState & { result: DecisionResult | null; at: number };

function actionError(status: number | null, error: string): string {
  if (status === 401) return "Your session expired. Sign in again.";
  if (status === 403) return "Your role can't do this. Ask a workspace admin.";
  if (status === null) return "The gateway is not reachable. Try again.";
  return error;
}

function refresh() {
  revalidatePath("/app/approvals");
  revalidatePath("/app");
}

/**
 * Approve or reject one held call (ReviewControls). The gateway decides exactly once: a
 * second click, or a second person, gets "already approved" back. Only an optional reason
 * is sent; an approval always runs the arguments the agent sent, never anything from here.
 */
export async function decideHeldCall(_prev: DecisionState, form: FormData): Promise<DecisionState> {
  const callId = String(form.get("call_id") ?? "");
  const decision = String(form.get("decision") ?? "");
  const reason = String(form.get("reason") ?? "").trim();
  const at = Date.now();
  if (!isCallId(callId)) return { error: "Missing call.", result: null, at };
  if (decision !== "approved" && decision !== "rejected") return { error: "Pick approve or reject.", result: null, at };
  if (reason.length > 500) return { error: "Keep the reason under 500 characters.", result: null, at };

  const verb = decision === "approved" ? "approve" : "reject";
  const result = await apiPost<{ approval: HeldCall }>(`/v1/approvals/${callId}/${verb}`, reason ? { reason } : {});
  refresh();
  if (!result.ok) return { error: actionError(result.status, result.error), result: null, at };
  const c = result.data.approval;
  return {
    error: null,
    result: { call_id: c.call_id, tool: c.tool, status: c.status, executed_at: c.executed_at, error: c.error },
    at,
  };
}

export type BulkState = ActionState & { rejected: number | null; skipped: string[] };

/** "Reject selected": each call is rejected once; calls already decided are reported, not retried. */
export async function rejectSelected(_prev: BulkState, form: FormData): Promise<BulkState> {
  const ids = [...new Set(form.getAll("call_id").map(String).filter(isCallId))];
  const reason = String(form.get("reason") ?? "").trim();
  if (ids.length === 0) return { error: "Select at least one call.", rejected: null, skipped: [] };
  if (ids.length > 100) return { error: "Reject at most 100 calls at once.", rejected: null, skipped: [] };
  if (reason.length > 500) return { error: "Keep the reason under 500 characters.", rejected: null, skipped: [] };
  const result = await apiPost<{ rejected: number; results: { call_id: string; error?: string }[] }>(
    "/v1/approvals/reject",
    { call_ids: ids, reason },
  );
  refresh();
  if (!result.ok) return { error: actionError(result.status, result.error), rejected: null, skipped: [] };
  const skipped = result.data.results.filter((r) => r.error).map((r) => `${r.call_id.slice(0, 8)}: ${r.error}`);
  return { error: null, rejected: result.data.rejected, skipped };
}

export type RerequestState = ActionState & { callId: string | null };

/** Ask again for a call whose outcome is unknown: a new held call that needs its own approval. */
export async function rerequestCall(_prev: RerequestState, form: FormData): Promise<RerequestState> {
  const callId = String(form.get("call_id") ?? "");
  if (!isCallId(callId)) return { error: "Missing call.", callId: null };
  const result = await apiPost<{ approval: HeldCall }>(`/v1/approvals/${callId}/rerequest`, {});
  refresh();
  if (!result.ok) return { error: actionError(result.status, result.error), callId: null };
  return { error: null, callId: result.data.approval.call_id };
}

export type RevokeState = ActionState & { revoked: boolean };

/** "Revoke this agent" from a held card: its token stops working and its pending calls can't run. */
export async function revokeAgentFromInbox(_prev: RevokeState, form: FormData): Promise<RevokeState> {
  const id = String(form.get("agent_id") ?? "");
  if (!isCallId(id)) return { error: "Missing agent.", revoked: false };
  const result = await apiPost(`/v1/agents/${encodeURIComponent(id)}/revoke`);
  refresh();
  revalidatePath("/app/agents");
  revalidatePath("/app/grants");
  if (!result.ok) return { error: actionError(result.status, result.error), revoked: false };
  return { error: null, revoked: true };
}

/** Add or change one approval rule. An empty agent means every agent. */
export async function savePolicy(_prev: ActionState, form: FormData): Promise<ActionState> {
  const tool = String(form.get("tool") ?? "").trim();
  const agent = String(form.get("agent_id") ?? "").trim();
  const mode = String(form.get("mode") ?? "");
  const ttlRaw = String(form.get("ttl_minutes") ?? "").trim();
  const distinct = form.get("require_distinct") === "on";
  if (!/^[a-z][a-z0-9_]{0,63}$/.test(tool)) return { error: "Pick a tool." };
  if (agent && !isCallId(agent)) return { error: "Pick an agent, or every agent." };
  if (!isPolicyMode(mode)) return { error: "Pick what happens to the call." };
  let ttl: number | undefined;
  if (mode === "hold" && ttlRaw) {
    const minutes = Number(ttlRaw);
    if (!Number.isInteger(minutes) || minutes < 1 || minutes > 43_200) {
      return { error: "Hold for 1 minute to 30 days (43,200 minutes), or leave it empty for the default." };
    }
    ttl = minutes * 60;
  }
  const result = await apiPut("/v1/policies", {
    tool,
    agent_id: agent || null,
    mode,
    ttl_seconds: ttl ?? null,
    require_distinct_from_creator: mode === "hold" && distinct,
  });
  revalidatePath("/app/approvals");
  if (!result.ok) return { error: actionError(result.status, result.error) };
  return { error: null };
}

export async function deletePolicy(_prev: ActionState, form: FormData): Promise<ActionState> {
  const id = String(form.get("policy_id") ?? "");
  if (!isCallId(id)) return { error: "Missing rule." };
  const result = await apiDelete(`/v1/policies/${id}`);
  revalidatePath("/app/approvals");
  if (!result.ok) return { error: actionError(result.status, result.error) };
  return { error: null };
}

/** "Stop managing in code" for one rule (admin): the dashboard owns it again, as it is now. */
export async function unmanagePolicy(_prev: ActionState, form: FormData): Promise<ActionState> {
  const id = String(form.get("policy_id") ?? "");
  if (!isCallId(id)) return { error: "Missing rule." };
  const result = await apiDelete(`/v1/policies/${id}/managed`);
  revalidatePath("/app/approvals");
  revalidatePath("/app/settings");
  if (!result.ok) return { error: actionError(result.status, result.error) };
  return { error: null };
}

export type ChannelState = ActionState & { secret: string | null; name: string | null };

function listOf(value: FormDataEntryValue | null): string[] {
  return String(value ?? "")
    .split(/[\s,;]+/)
    .map((s) => s.trim())
    .filter(Boolean);
}

/** Add a channel. A webhook's signing secret comes back here once and is never shown again. */
export async function createChannel(_prev: ChannelState, form: FormData): Promise<ChannelState> {
  const kind = String(form.get("kind") ?? "");
  const name = String(form.get("name") ?? "").trim();
  const url = String(form.get("url") ?? "").trim();
  const recipients = listOf(form.get("recipients"));
  const events = form.getAll("events").map(String);
  const fail = (error: string): ChannelState => ({ error, secret: null, name: null });
  if (kind !== "webhook" && kind !== "slack" && kind !== "email") return fail("Pick a channel type.");
  if (!name || name.length > 80) return fail("Give the channel a name (up to 80 characters).");
  if (kind !== "email" && !url) return fail("Paste the URL to post to.");
  if (kind === "email" && recipients.length === 0) return fail("Add at least one email address.");
  if (events.length === 0) return fail("Pick at least one event.");
  const result = await apiPost<{ channel: { name: string }; signing_secret?: string }>("/v1/settings/notifications", {
    kind,
    name,
    ...(kind === "email" ? { recipients } : { url }),
    events,
  });
  revalidatePath("/app/settings");
  if (!result.ok) return fail(actionError(result.status, result.error));
  return { error: null, secret: result.data.signing_secret ?? null, name: result.data.channel.name };
}

/** Turn a channel on or off. */
export async function setChannelEnabled(_prev: ActionState, form: FormData): Promise<ActionState> {
  const id = String(form.get("channel_id") ?? "");
  if (!isCallId(id)) return { error: "Missing channel." };
  const result = await apiPut(`/v1/settings/notifications/${id}`, { enabled: form.get("enabled") === "true" });
  revalidatePath("/app/settings");
  if (!result.ok) return { error: actionError(result.status, result.error) };
  return { error: null };
}

export async function deleteChannel(_prev: ActionState, form: FormData): Promise<ActionState> {
  const id = String(form.get("channel_id") ?? "");
  if (!isCallId(id)) return { error: "Missing channel." };
  const result = await apiDelete(`/v1/settings/notifications/${id}`);
  revalidatePath("/app/settings");
  if (!result.ok) return { error: actionError(result.status, result.error) };
  return { error: null };
}

export type TestState = ActionState & { outcome: string | null };

/** Send a test notification now and report what the receiver said. */
export async function testChannel(_prev: TestState, form: FormData): Promise<TestState> {
  const id = String(form.get("channel_id") ?? "");
  if (!isCallId(id)) return { error: "Missing channel.", outcome: null };
  const result = await apiPost<{
    delivery: { state: string; last_status: number | null; last_error: string | null; next_attempt_at: string };
  }>(`/v1/settings/notifications/${id}/test`, {});
  revalidatePath("/app/settings");
  if (!result.ok) return { error: actionError(result.status, result.error), outcome: null };
  const d = result.data.delivery;
  if (d.state === "delivered") return { error: null, outcome: `Delivered${d.last_status ? ` (HTTP ${d.last_status})` : ""}.` };
  if (d.state === "failed") return { error: `Not delivered: ${d.last_error ?? "the receiver refused it"}.`, outcome: null };
  return { error: `Not delivered yet: ${d.last_error ?? "the receiver did not answer"}. It will be retried.`, outcome: null };
}
