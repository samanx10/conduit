"use server";

import { apiPost } from "@/lib/api";

/** Approving or refusing a `conduit init` sign-in. The gateway checks the role. */
export async function decideCliLogin(code: string, approve: boolean): Promise<{ error: string | null }> {
  const result = await apiPost(`/v1/cli/logins/${encodeURIComponent(code)}/${approve ? "approve" : "deny"}`);
  if (result.ok) return { error: null };
  if (result.status === 401) return { error: "Your session expired. Sign in again." };
  if (result.status === null) return { error: "The gateway did not answer. Check your terminal before trying again." };
  return { error: result.error };
}
