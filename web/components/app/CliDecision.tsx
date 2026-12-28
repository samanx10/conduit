"use client";

import { useId, useState, useTransition } from "react";

import { decideCliLogin } from "@/app/app/cli-actions";
import { DemoLock } from "@/components/app/DemoLock";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Spinner } from "@/components/ui/spinner";

export function CliDecision({ code, clientName, workspace }: { code: string; clientName: string; workspace: string }) {
  const [matches, setMatches] = useState(false);
  const [decided, setDecided] = useState<"approved" | "refused" | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [pending, start] = useTransition();
  const id = useId();

  function decide(approve: boolean) {
    start(async () => {
      setError(null);
      const res = await decideCliLogin(code, approve);
      if (res.error) setError(res.error);
      else setDecided(approve ? "approved" : "refused");
    });
  }

  if (decided) {
    return (
      <p role="status" className="border-t border-line pt-6 text-sm text-fg">
        {decided === "approved"
          ? "Approved. Go back to your terminal to finish. You can close this page."
          : "Refused. Nothing was signed in. You can close this page."}
      </p>
    );
  }

  return (
    <div className="flex max-w-lg flex-col gap-6 border-t border-line pt-6">
      <dl className="grid gap-4">
        <div>
          <dt className="text-xs text-muted">Code</dt>
          <dd className="font-mono text-2xl tracking-wide text-fg">{code}</dd>
        </div>
        <div>
          <dt className="text-xs text-muted">The machine calls itself</dt>
          <dd className="font-mono text-13 wrap-anywhere text-fg">{clientName}</dd>
        </div>
      </dl>
      <div className="grid gap-2 text-13 text-muted">
        <p>
          For 15 minutes it can add MCP servers to <span className="text-fg">{workspace}</span>, mark their tools as runnable
          without approval, and create agents with access to tools.
        </p>
        <p>It can&apos;t approve held calls, change approval rules or settings, or make API keys.</p>
      </div>
      <DemoLock min="admin" className="w-full items-stretch">
        <div className="flex w-full flex-col gap-4">
          <div className="flex items-center gap-2.5">
            <Checkbox id={id} checked={matches} onCheckedChange={(v) => setMatches(v === true)} disabled={pending} />
            <label htmlFor={id} className="cursor-pointer text-13 text-fg">
              This code matches the one in my terminal
            </label>
          </div>
          <div className="flex flex-wrap gap-2">
            <Button variant="primary" disabled={!matches || pending} onClick={() => decide(true)}>
              {pending ? <Spinner aria-hidden="true" /> : null}
              Approve
            </Button>
            <Button disabled={pending} onClick={() => decide(false)}>
              Refuse
            </Button>
          </div>
        </div>
      </DemoLock>
      <p role="alert" className="text-13 text-fail empty:hidden">
        {error}
      </p>
    </div>
  );
}
