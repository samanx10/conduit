"use client";

import { useActionState, useState } from "react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import type { FormAction } from "@/lib/action-state";

/**
 * Approve or reject one held tool call. Rejecting asks for a confirmation, because the
 * agent gets a REJECTED error and the call never runs. The decision is exactly-once on
 * the gateway (a conditional UPDATE), so a second click or a second admin gets an error.
 */
export function ReviewControls({ action, callId }: { action: FormAction; callId: string }) {
  const [state, formAction, pending] = useActionState(action, { error: null });
  const [confirming, setConfirming] = useState(false);

  return (
    <form action={formAction} className="mt-4 flex flex-wrap items-center gap-2">
      <input type="hidden" name="call_id" value={callId} />
      {confirming ? (
        <>
          <p className="w-full text-sm text-fg">Reject this call? The agent gets REJECTED and it never runs.</p>
          <label className="flex w-full max-w-md flex-col gap-1 text-xs text-muted">
            Reason (optional; the agent can read it)
            <Input name="reason" maxLength={500} placeholder="Not requested by the account owner" />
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
          <Button variant="primary" disabled={pending} name="decision" value="approved">
            Approve and run
          </Button>
          <Button type="button" disabled={pending} onClick={() => setConfirming(true)}>
            Reject
          </Button>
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
