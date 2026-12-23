"use client";

import { Check, Plug, X } from "lucide-react";
import Link from "next/link";
import { useRouter } from "next/navigation";
import { useState, useTransition } from "react";

import { type ConnectionTest, testConnection } from "@/app/app/governance-actions";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/spinner";

const STEP_LABEL: Record<string, string> = {
  agent: "Agent",
  secret: "Secret",
  token: "Token",
  tools_list: "Tools",
  search: "Search",
};

/**
 * Test connection (audit CPR-24). The gateway does what a client would: checks
 * the secret when it has one, issues a token, asks /mcp for the tool list and,
 * when search_documents is granted, runs one audited search. With no secret
 * (an existing agent) everything but the secret is checked.
 */
export function TestConnection({
  agentId,
  clientSecret,
  canSearch,
}: {
  agentId: string;
  clientSecret?: string;
  canSearch: boolean;
}) {
  const [result, setResult] = useState<ConnectionTest | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [pending, start] = useTransition();
  const router = useRouter();

  function run() {
    start(async () => {
      setError(null);
      const res = await testConnection(agentId, { clientSecret, search: canSearch });
      if (res.ok) {
        setResult(res.data);
        // The agent now has a last-seen time and a call: show it in the list behind.
        router.refresh();
      } else {
        setResult(null);
        setError(res.error);
      }
    });
  }

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-3">
        <Button type="button" size="sm" onClick={run} disabled={pending}>
          {pending ? <Spinner /> : <Plug aria-hidden="true" />}
          {result ? "Test again" : "Test connection"}
        </Button>
        <p className="text-xs text-muted">
          {clientSecret ? "Checks the secret, a token and the tool list" : "Checks a token and the tool list"}
          {canSearch ? ", then runs one search." : "."}
        </p>
      </div>
      <p role="alert" className="text-xs text-danger empty:hidden">
        {error}
      </p>
      {result ? (
        <div aria-live="polite" className="rounded-md border border-line p-3 text-13">
          <p className="font-medium text-fg">
            {result.ok ? "Connected." : result.revoked ? "This agent is revoked." : "The connection failed."}
            {result.ok && result.no_grants ? " It has no tools granted yet, so it can only check its own held calls." : null}
          </p>
          <ol className="mt-2 grid gap-1.5">
            {result.steps.map((step) => (
              <li key={step.step} className="flex items-start gap-2">
                {step.ok ? (
                  <Check aria-hidden="true" className="mt-0.5 size-3.5 shrink-0 text-ok" />
                ) : (
                  <X aria-hidden="true" className="mt-0.5 size-3.5 shrink-0 text-danger" />
                )}
                <span>
                  <span className="text-muted">{STEP_LABEL[step.step] ?? step.step}: </span>
                  <span className="sr-only">{step.ok ? "passed. " : "failed. "}</span>
                  {step.detail}
                </span>
              </li>
            ))}
          </ol>
          {result.tools.length ? (
            <p className="mt-2 text-xs text-muted">
              Tools it sees: <span className="font-mono text-fg">{result.tools.join(", ")}</span>
            </p>
          ) : null}
          {result.audit_path ? (
            <Link href={result.audit_path} className="mt-2 inline-block text-xs text-accent underline-offset-4 hover:underline">
              See the search in the audit log
            </Link>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
