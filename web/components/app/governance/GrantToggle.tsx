"use client";

import { Check } from "lucide-react";
import { useActionState } from "react";

import { setGrant } from "@/app/app/governance-actions";
import { Button } from "@/components/ui/button";
import type { ActionState } from "@/lib/action-state";
import { cn } from "@/lib/utils";

/** One agent x one tool. Pressed means granted; pressing flips it. */
export function GrantToggle({
  agentId,
  agentName,
  tool,
  granted,
  disabled,
}: {
  agentId: string;
  agentName: string;
  tool: string;
  granted: boolean;
  disabled?: boolean;
}) {
  const [state, formAction, pending] = useActionState<ActionState, FormData>(setGrant, { error: null });
  return (
    <form action={formAction} className="flex flex-col items-start gap-1">
      <input type="hidden" name="agent_id" value={agentId} />
      <input type="hidden" name="tool" value={tool} />
      <input type="hidden" name="op" value={granted ? "revoke" : "grant"} />
      <Button
        type="submit"
        size="sm"
        variant={granted ? "secondary" : "ghost"}
        aria-pressed={granted}
        // The name starts with the visible text (WCAG 2.5.3); aria-pressed says whether it is on.
        aria-label={`${granted ? "Granted" : "Grant"} ${tool} for ${agentName}`}
        disabled={pending || disabled}
        className={cn(
          "min-w-28 justify-start font-mono text-xs",
          granted ? "text-fg" : "border border-dashed border-line-strong text-muted",
          pending && "opacity-60",
        )}
      >
        {granted ? <Check aria-hidden="true" className="text-ok" /> : null}
        {pending ? "Saving…" : granted ? "Granted" : "Grant"}
      </Button>
      <p role="alert" className="text-xs text-danger empty:hidden">
        {state.error}
      </p>
    </form>
  );
}
