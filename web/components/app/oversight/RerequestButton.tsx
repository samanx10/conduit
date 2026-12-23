"use client";

import { useRouter } from "next/navigation";
import { useActionState } from "react";
import { toast } from "sonner";

import { type RerequestState, rerequestCall } from "@/app/app/approval-actions";
import { announceApprovalsChanged } from "@/components/app/oversight/pending-store";
import { Button } from "@/components/ui/button";
import { approvalsHref } from "@/lib/approvals-format";

const initial: RerequestState = { error: null, callId: null };

/**
 * For a call whose outcome is unknown: hold the same arguments again as a new
 * call. It runs only if someone approves it, so check the target system first.
 */
export function RerequestButton({ callId }: { callId: string }) {
  const router = useRouter();
  // Raised from the action: the button gives way to a link in the same render.
  const [state, action, pending] = useActionState(async (prev: RerequestState, form: FormData) => {
    const next = await rerequestCall(prev, form);
    if (next.callId) {
      announceApprovalsChanged();
      const href = approvalsHref("pending", undefined, { call: next.callId });
      toast.success("Held again as a new call. It runs only if someone approves it.", {
        action: { label: "View", onClick: () => router.push(href) },
      });
    }
    return next;
  }, initial);
  return (
    <form action={action} className="flex flex-wrap items-center gap-2">
      <input type="hidden" name="call_id" value={callId} />
      <Button type="submit" size="sm" disabled={pending}>
        {pending ? "Holding again…" : "Re-request approval"}
      </Button>
      {state.error ? (
        <p role="alert" className="w-full text-xs text-danger">
          {state.error}
        </p>
      ) : null}
    </form>
  );
}
