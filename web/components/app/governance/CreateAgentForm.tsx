"use client";

import { TriangleAlert } from "lucide-react";
import { useActionState } from "react";

import { type CreateAgentState, createAgent } from "@/app/app/governance-actions";
import { CodeBlock } from "@/components/app/governance/CodeBlock";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { mcpConfigSnippet } from "@/lib/governance-format";

/**
 * Create an agent. The client secret is returned by the gateway once, held only in
 * this component's state, and gone on the next navigation: the gateway keeps a hash.
 */
export function CreateAgentForm({ gatewayUrl }: { gatewayUrl: string }) {
  const [state, formAction, pending] = useActionState<CreateAgentState, FormData>(createAgent, {
    error: null,
    created: null,
  });
  const created = state.created;
  const snippet = created ? mcpConfigSnippet(gatewayUrl, created.clientId) : null;

  return (
    <div className="flex flex-col gap-6">
      <form action={formAction} className="flex flex-wrap items-end gap-2">
        <div className="flex min-w-56 flex-1 flex-col gap-1.5">
          <Label htmlFor="agent-name">Agent name</Label>
          <Input id="agent-name" name="name" required maxLength={80} placeholder="support-triage" autoComplete="off" />
        </div>
        <Button type="submit" variant="primary" disabled={pending}>
          {pending ? "Creating…" : "Create agent"}
        </Button>
        <p role="alert" className="w-full text-sm text-danger empty:hidden">
          {state.error}
        </p>
      </form>

      {created && snippet ? (
        <section aria-labelledby="new-secret" className="rounded-md border border-accent-line bg-accent-soft p-4">
          <h3 id="new-secret" className="flex items-center gap-2 text-sm font-medium text-fg">
            <TriangleAlert aria-hidden="true" className="size-4 text-accent" />
            Copy the secret for {created.name} now
          </h3>
          <p className="mt-1 text-sm text-muted">
            This is the only time it is shown. Conduit stores a hash; if it is lost, revoke the agent and create a new one.
          </p>
          <dl className="mt-4 grid gap-3 text-sm">
            <div className="grid gap-1">
              <dt className="text-xs text-muted">client_id</dt>
              <dd className="font-mono text-xs break-all text-fg">{created.clientId}</dd>
            </div>
            <div className="grid gap-1">
              <dt className="text-xs text-muted">client_secret</dt>
              <dd className="flex flex-wrap items-center gap-2">
                <code className="rounded-xs bg-surface px-1.5 py-1 font-mono text-xs break-all text-fg">{created.secret}</code>
              </dd>
            </div>
          </dl>
          <div className="mt-4 grid gap-4">
            <CodeBlock label="1. Secret (store it in your agent's secrets)" code={`CONDUIT_CLIENT_SECRET=${created.secret}`} />
            <CodeBlock label="2. Get a token (expires in minutes)" code={snippet.token} />
            <CodeBlock label="3. mcp.json" code={snippet.config} />
          </div>
        </section>
      ) : null}
    </div>
  );
}
