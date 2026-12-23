"use client";

import { useRouter } from "next/navigation";
import { useActionState, useEffect, useRef, useState } from "react";
import { toast } from "sonner";

import { type DecisionState, decideHeldCall } from "@/app/app/approval-actions";
import { announceApprovalsChanged } from "@/components/app/oversight/pending-store";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { approvalsHref, decisionToast } from "@/lib/approvals-format";
import { submitKeepingValues } from "@/lib/form-submit";

const initial: DecisionState = { error: null, result: null, at: 0 };

/**
 * Approve or reject one held tool call. Rejecting asks for a confirmation, because the
 * agent gets a REJECTED error and the call never runs. The decision is exactly-once on
 * the gateway (a conditional UPDATE), so a second click or a second admin gets an error.
 * The card leaves the inbox once decided, so the outcome is told in a toast that links
 * to the decided call.
 */
export function ReviewControls({ callId, approveBlocked = null }: { callId: string; approveBlocked?: string | null }) {
  const router = useRouter();
  // The toast is raised from the action itself: once decided, the card (and
  // this component) leaves the inbox in the same render that brings the result.
  const [state, formAction, pending] = useActionState(async (prev: DecisionState, form: FormData) => {
    const next = await decideHeldCall(prev, form);
    if (next.result) {
      announceApprovalsChanged();
      const { title, tone } = decisionToast(next.result);
      const href = approvalsHref("history", undefined, { call: next.result.call_id });
      toast[tone](title, { action: { label: "View", onClick: () => router.push(href) } });
    }
    return next;
  }, initial);
  const [confirming, setConfirming] = useState(false);
  const reason = useRef<HTMLInputElement>(null);
  const blockedId = `approve-blocked-${callId}`;

  useEffect(() => {
    if (confirming) reason.current?.focus();
  }, [confirming]);

  return (
    <form onSubmit={submitKeepingValues(formAction)} className="mt-4 flex flex-wrap items-center gap-2">
      <input type="hidden" name="call_id" value={callId} />
      {confirming ? (
        <>
          <p className="w-full text-sm text-fg">Reject this call? The agent gets REJECTED and it never runs.</p>
          <label className="flex w-full max-w-md flex-col gap-1 text-xs text-muted">
            Reason (optional; the agent can read it)
            <Input ref={reason} name="reason" maxLength={500} placeholder="Not requested by the account owner" />
          </label>
          <Button variant="danger" disabled={pending} name="decision" value="rejected">
            Confirm rejection
          </Button>
          <Button type="button" disabled={pending} onClick={() => setConfirming(false)}>
            Go back
          </Button>
        </>
      ) : (
        <>
          <Button
            variant="primary"
            disabled={pending || approveBlocked !== null}
            aria-describedby={approveBlocked ? blockedId : undefined}
            name="decision"
            value="approved"
            data-action="approve"
          >
            Approve and run
          </Button>
          <Button type="button" disabled={pending} onClick={() => setConfirming(true)} data-action="reject">
            Reject
          </Button>
          {approveBlocked ? (
            <p id={blockedId} className="w-full text-sm text-muted">
              {approveBlocked}
            </p>
          ) : null}
        </>
      )}
      {pending && (
        <span role="status" className="text-sm text-muted">
          Saving decision…
        </span>
      )}
      {state.error && (
        <p role="alert" className="w-full text-sm text-danger">
          {state.error}
        </p>
      )}
    </form>
  );
}
