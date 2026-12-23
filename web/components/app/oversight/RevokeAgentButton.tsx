"use client";

import { useActionState, useEffect, useState } from "react";
import { toast } from "sonner";

import { revokeAgentFromInbox, type RevokeState } from "@/app/app/approval-actions";
import { announceApprovalsChanged } from "@/components/app/oversight/pending-store";
import { Button } from "@/components/ui/button";

const initial: RevokeState = { error: null, revoked: false };

/**
 * "Revoke this agent" from a held card, for a call that should never have been
 * made. Revoking stops the agent's token at once; its held calls can no longer
 * run (approving one returns REVOKED), and it gets no new tokens.
 */
export function RevokeAgentButton({ agentId, agentName }: { agentId: string; agentName: string }) {
  const [confirming, setConfirming] = useState(false);
  const [state, action, pending] = useActionState(revokeAgentFromInbox, initial);

  useEffect(() => {
    if (!state.revoked) return;
    announceApprovalsChanged();
    toast.success(`Revoked ${agentName}. Its token no longer works, and its held calls can't run.`);
  }, [state, agentName]);

  if (state.revoked) return <p className="text-xs text-muted">{agentName} is revoked.</p>;
  if (!confirming) {
    return (
      <Button type="button" variant="ghost" size="sm" onClick={() => setConfirming(true)}>
        Revoke this agent
      </Button>
    );
  }
  return (
    <form action={action} className="flex flex-wrap items-center gap-2">
      <input type="hidden" name="agent_id" value={agentId} />
      <p className="w-full text-sm text-fg">
        Revoke {agentName}? Its token stops working now, and none of its held calls can run.
      </p>
      <Button type="submit" variant="danger" size="sm" disabled={pending}>
        {pending ? "Revoking…" : "Confirm revoke"}
      </Button>
      <Button type="button" size="sm" disabled={pending} onClick={() => setConfirming(false)}>
        Go back
      </Button>
      {state.error ? (
        <p role="alert" className="w-full text-sm text-danger">
          {state.error}
        </p>
      ) : null}
    </form>
  );
}
