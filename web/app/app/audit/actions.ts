"use server";

import { revalidatePath } from "next/cache";

import type { ActionState } from "@/lib/action-state";
import { setRetention } from "@/lib/audit";
import { RETENTION_MAX, RETENTION_MIN } from "@/lib/audit-format";

/**
 * Set how long audit rows are kept, or keep them forever. Owner only (the
 * gateway refuses anyone else). Rows are deleted by the scheduled
 * `migrate prune-audit` job, not by this action.
 */
export async function saveRetention(_prev: ActionState, form: FormData): Promise<ActionState> {
  const raw = String(form.get("retention_days") ?? "").trim();
  let days: number | null = null;
  if (raw !== "" && raw !== "forever") {
    const n = Number(raw);
    if (!Number.isInteger(n) || n < RETENTION_MIN || n > RETENTION_MAX) {
      return { error: `Keep rows for ${RETENTION_MIN} to ${RETENTION_MAX} days, or forever.` };
    }
    days = n;
  }
  const result = await setRetention(days);
  revalidatePath("/app/settings");
  if (!result.ok) {
    if (result.status === 401) return { error: "Your session expired. Sign in again." };
    if (result.status === 403) return { error: "Only the workspace owner can change retention." };
    if (result.status === null) return { error: "The gateway is not reachable. Try again." };
    return { error: result.error };
  }
  return { error: null };
}
