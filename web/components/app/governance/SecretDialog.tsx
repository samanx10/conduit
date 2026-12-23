"use client";

import { Download, ExternalLink, TriangleAlert } from "lucide-react";
import { useRouter } from "next/navigation";
import { useEffect, useId, useState } from "react";

import { CodeBlock } from "@/components/app/governance/CodeBlock";
import { CopyButton } from "@/components/app/governance/CopyButton";
import { TestConnection } from "@/components/app/governance/TestConnection";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Label } from "@/components/ui/label";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { CLIENTS, envFile, envFileName, looksInternal, tracebaseDeepLink } from "@/lib/connect";
import { formatTimestamp } from "@/lib/format";
import type { Connect } from "@/lib/governance";

export type Revealed = {
  /** What happened, for the title: "created", "rotated" or "key". */
  kind: "created" | "rotated" | "key";
  agentId: string;
  agentName: string;
  clientId: string;
  clientSecret?: string;
  mcpKey?: { key: string; expires_at: string };
  mcpKeyError?: string | null;
  oldSecretValidUntil?: string | null;
  connect: Connect;
  grants: string[];
  tracebase?: boolean;
};

const HELP: Record<string, string> = {
  claude_code: "Run in a terminal. Claude Code saves the server with the key, so it keeps working after the shell closes.",
  cursor:
    "Put this in .cursor/mcp.json (one project) or ~/.cursor/mcp.json (every project), and set CONDUIT_MCP_KEY in the environment Cursor starts from.",
  claude_desktop:
    "Paste into claude_desktop_config.json (Settings, Developer, Edit Config) and restart Claude Desktop. It needs Node.js for npx.",
  curl_bash: "For scripts and agents you write yourself. The token lasts a few minutes; ask for a new one when it expires.",
  curl_pwsh: "The same exchange in Windows PowerShell 5.1 or PowerShell 7.",
};

/**
 * Shows a secret, a key and the ways to connect, once. The dialog can't be
 * dismissed until the person confirms they saved what they need, and leaving
 * the page asks first (audit CUX-16). Nothing here is stored: closing it is
 * the last time the secret exists outside the client it was pasted into.
 */
export function SecretDialog({
  revealed,
  tracebaseUrl,
  onDone,
}: {
  revealed: Revealed | null;
  tracebaseUrl: string;
  onDone: () => void;
}) {
  const [saved, setSaved] = useState(false);
  const router = useRouter();
  const ackId = useId();
  const open = revealed !== null;

  useEffect(() => {
    if (!open || saved) return;
    const warn = (event: BeforeUnloadEvent) => {
      event.preventDefault();
    };
    window.addEventListener("beforeunload", warn);
    return () => window.removeEventListener("beforeunload", warn);
  }, [open, saved]);

  if (!revealed) return null;
  const { connect } = revealed;
  const hasKey = Boolean(revealed.mcpKey);
  const connection = connect.connection_string;
  const firstTab = revealed.tracebase && connection ? "tracebase" : hasKey ? "claude_code" : "curl_bash";
  const title =
    revealed.kind === "created"
      ? `${revealed.agentName} is ready`
      : revealed.kind === "rotated"
        ? `New secret for ${revealed.agentName}`
        : `New MCP key for ${revealed.agentName}`;

  function downloadEnv() {
    const text = envFile(connect, revealed!.agentName, {
      clientId: revealed!.clientId,
      clientSecret: revealed!.clientSecret,
      mcpKey: revealed!.mcpKey?.key,
    });
    const url = URL.createObjectURL(new Blob([text], { type: "text/plain" }));
    const a = document.createElement("a");
    a.href = url;
    a.download = envFileName(revealed!.agentName);
    a.click();
    URL.revokeObjectURL(url);
  }

  function done() {
    setSaved(false);
    onDone();
    router.refresh();
  }

  return (
    <Dialog open={open} onOpenChange={(next) => (!next && saved ? done() : undefined)}>
      <DialogContent
        showCloseButton={false}
        className="max-h-[calc(100dvh-2rem)] grid-cols-[minmax(0,1fr)] overflow-y-auto sm:max-w-3xl"
        onEscapeKeyDown={(e) => !saved && e.preventDefault()}
        onInteractOutside={(e) => !saved && e.preventDefault()}
      >
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>
            Copy what you need now. This is the only time {revealed.clientSecret && hasKey ? "the secret and the key are" : revealed.clientSecret ? "the secret is" : "the key is"}{" "}
            shown: Conduit keeps only a hash.
          </DialogDescription>
        </DialogHeader>

        <section aria-label="Credentials" className="rounded-md border border-accent-line bg-accent-soft p-4">
          <p className="flex items-center gap-2 text-sm font-medium text-fg">
            <TriangleAlert aria-hidden="true" className="size-4 text-accent" />
            Store these in your agent&apos;s secrets, not in code
          </p>
          <dl className="mt-3 grid gap-3 text-sm">
            <Credential label="Client id" value={revealed.clientId} />
            {revealed.clientSecret ? <Credential label="Client secret" value={revealed.clientSecret} secret /> : null}
            {revealed.mcpKey ? (
              <Credential
                label={`MCP key, works until ${formatTimestamp(revealed.mcpKey.expires_at)}`}
                value={revealed.mcpKey.key}
                secret
              />
            ) : null}
          </dl>
          {revealed.oldSecretValidUntil ? (
            <p className="mt-3 text-xs text-muted">
              The old secret keeps working until {formatTimestamp(revealed.oldSecretValidUntil)}, so you can switch without downtime.
            </p>
          ) : revealed.kind === "rotated" ? (
            <p className="mt-3 text-xs text-muted">The old secret stopped working now.</p>
          ) : null}
          {revealed.mcpKeyError ? (
            <p role="alert" className="mt-3 text-xs text-danger">
              {revealed.mcpKeyError}
            </p>
          ) : null}
          <Button type="button" size="sm" className="mt-3" onClick={downloadEnv}>
            <Download aria-hidden="true" />
            Download .env
          </Button>
        </section>

        <section aria-label="Connect">
          <h3 className="text-sm font-medium text-fg">Connect a client</h3>
          <p className="mt-1 text-13 text-muted">
            {hasKey
              ? "Claude Code, Cursor and Claude Desktop use the MCP key, which lasts until it expires or is revoked. Scripts trade the client secret for a token that lasts a few minutes."
              : "Scripts trade the client secret for a token that lasts a few minutes. For Claude Code, Cursor or Claude Desktop, create an MCP key from the agent's menu."}
          </p>
          {looksInternal(connect.gateway_url) ? (
            <p className="mt-2 text-xs text-accent">
              {connect.gateway_url} looks like an address inside a container network. Set GATEWAY_PUBLIC_URL on the gateway to the
              address agents use.
            </p>
          ) : null}
          <Tabs defaultValue={firstTab} className="mt-3">
            <TabsList className="overflow-x-auto">
              {revealed.tracebase && connection ? <TabsTrigger value="tracebase">Tracebase</TabsTrigger> : null}
              {CLIENTS.map((c) => (
                <TabsTrigger key={c.id} value={c.id}>
                  {c.label}
                </TabsTrigger>
              ))}
              {!revealed.tracebase && connection ? <TabsTrigger value="tracebase">Tracebase</TabsTrigger> : null}
            </TabsList>
            {connection ? (
              <TabsContent value="tracebase" className="grid gap-3">
                <p className="text-13 text-muted">
                  Paste this connection string in Tracebase under Settings, Conduit. It holds the client secret.
                </p>
                <CodeBlock label="Connection string" code={connection} />
                <a
                  href={tracebaseDeepLink(tracebaseUrl, connection)}
                  target="_blank"
                  rel="noreferrer noopener"
                  className="inline-flex w-fit items-center gap-1.5 text-13 text-accent underline-offset-4 hover:underline"
                >
                  Open in Tracebase
                  <ExternalLink aria-hidden="true" className="size-3.5" />
                  <span className="sr-only">(opens in a new tab; the secret stays in the link&apos;s fragment)</span>
                </a>
              </TabsContent>
            ) : null}
            {CLIENTS.map((c) => (
              <TabsContent key={c.id} value={c.id} className="grid gap-2">
                <p className="text-13 text-muted">{HELP[c.id]}</p>
                {!hasKey && ["claude_code", "cursor", "claude_desktop"].includes(c.id) ? (
                  <p className="text-xs text-muted">This snippet needs an MCP key in place of the placeholder.</p>
                ) : null}
                <CodeBlock label={c.label} code={connect.snippets[c.id]} />
              </TabsContent>
            ))}
          </Tabs>
        </section>

        <section aria-label="Test connection" className="border-t border-line pt-4">
          <TestConnection
            agentId={revealed.agentId}
            clientSecret={revealed.clientSecret}
            canSearch={revealed.grants.includes("search_documents")}
          />
        </section>

        <DialogFooter className="items-center border-t border-line pt-4 sm:justify-between">
          <div className="flex items-center gap-2">
            <Checkbox id={ackId} checked={saved} onCheckedChange={(v) => setSaved(v === true)} />
            <Label htmlFor={ackId} className="text-13 text-fg">
              I&apos;ve saved {revealed.clientSecret ? "the secret" : "the key"}
            </Label>
          </div>
          <Button type="button" variant="primary" disabled={!saved} onClick={done}>
            Done
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function Credential({ label, value, secret }: { label: string; value: string; secret?: boolean }) {
  return (
    <div className="grid gap-1">
      <dt className="text-xs text-muted">{label}</dt>
      <dd className="flex flex-wrap items-center gap-2">
        <code className="rounded-xs bg-surface px-1.5 py-1 font-mono text-xs break-all text-fg">{value}</code>
        <CopyButton value={value} label={secret ? "Copy" : "Copy id"} />
      </dd>
    </div>
  );
}
