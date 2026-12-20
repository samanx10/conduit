"use client";

import { useActionState, useState } from "react";

import { revokeAgent } from "@/app/app/governance-actions";
import { Button } from "@/components/ui/button";
import type { ActionState } from "@/lib/action-state";

/** Revoke asks first: the agent's very next call is refused, and it can't be undone. */
export function RevokeAgentButton({ agentId, name }: { agentId: string; name: string }) {
  const [state, formAction, pending] = useActionState<ActionState, FormData>(revokeAgent, { error: null });
  const [confirming, setConfirming] = useState(false);

  return (
    <form action={formAction} className="flex flex-wrap items-center justify-end gap-2">
      <input type="hidden" name="agent_id" value={agentId} />
      {confirming ? (
        <>
          <span className="text-13 text-fg">Revoke {name}? Its next call fails. This can&apos;t be undone.</span>
          <Button type="submit" variant="danger" size="sm" disabled={pending}>
            {pending ? "Revoking…" : "Revoke"}
          </Button>
          <Button type="button" size="sm" disabled={pending} onClick={() => setConfirming(false)}>
            Keep
          </Button>
        </>
      ) : (
        <Button type="button" variant="ghost" size="sm" onClick={() => setConfirming(true)}>
          Revoke
        </Button>
      )}
      <p role="alert" className="w-full text-right text-xs text-danger empty:hidden">
        {state.error}
      </p>
    </form>
  );
}
