"use server";

import { apiPost } from "@/lib/api";
import { beginConnection } from "@/lib/connection-oauth";

export async function connectSlack(): Promise<{ error: string }> {
  return beginConnection("slack", "/v1/slack/install");
}

export async function linkSlack(code: string): Promise<{ error: string | null }> {
  const result = await apiPost(`/v1/slack/link/${encodeURIComponent(code)}`);
  if (result.ok) return { error: null };
  if (result.status === 401) return { error: "Your session expired. Sign in and open the link again." };
  if (result.status === 403) return { error: "You need to be a member of this workspace to link your Slack account." };
  if (result.status === 400 || result.status === 404 || result.status === 409) {
    return { error: "This link is no longer available. Click the decision in Slack to get a fresh link." };
  }
  if (result.status === null) return { error: "The gateway did not answer. Try again." };
  return { error: result.error };
}
