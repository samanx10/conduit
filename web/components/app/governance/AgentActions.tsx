"use client";

import { Activity, FileX2, KeyRound, MoreHorizontal, Pencil, Plug, RefreshCw, Terminal, Trash2 } from "lucide-react";
import Link from "next/link";
import { useActionState, useEffect, useId, useState, useTransition } from "react";

import {
  createMcpKey,
  listAgentMcpKeys,
  revokeAgent,
  revokeMcpKey,
  rotateSecret,
  updateAgent,
} from "@/app/app/governance-actions";
import { CodeBlock } from "@/components/app/governance/CodeBlock";
import { GroupChoices } from "@/components/app/governance/GroupChoices";
import { ManagedEditNote, ManagedRemoveNote } from "@/components/app/governance/Managed";
import { type Revealed, SecretDialog } from "@/components/app/governance/SecretDialog";
import { TestConnection } from "@/components/app/governance/TestConnection";
import { useCan } from "@/components/app/WorkspaceProvider";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Spinner } from "@/components/ui/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import type { ActionState } from "@/lib/action-state";
import { buildSnippets, CLIENTS, type ConnectUrls } from "@/lib/connect";
import { formatTimestamp } from "@/lib/format";
import { daysLeft, parseGroups } from "@/lib/governance-format";
import type { AgentRow, McpKeyRow } from "@/lib/governance";

type Panel = "test" | "edit" | "keys" | "rotate" | "revoke" | "connect" | null;

/**
 * The row menu on the Agents page (audit CUX-15): test the connection, see
 * how to connect, edit name, description and groups, manage MCP keys, rotate
 * the secret, open the agent's activity, stop managing it in code, revoke.
 * Changes need the admin role; for anyone else those items are disabled and
 * say why. `onUnmanage` is set only for an admin and an agent a file manages.
 */
export function AgentActions({
  agent,
  urls,
  tracebaseUrl,
  workspaceGroups = [],
  onUnmanage,
}: {
  agent: AgentRow;
  urls: ConnectUrls;
  tracebaseUrl: string;
  workspaceGroups?: readonly string[];
  onUnmanage?: () => void;
}) {
  const canAdmin = useCan("admin");
  const [panel, setPanel] = useState<Panel>(null);
  const [revealed, setRevealed] = useState<Revealed | null>(null);
  const revoked = agent.revoked_at !== null;
  const close = () => setPanel(null);
  const adminHint = canAdmin ? undefined : "Needs the admin role";

  return (
    <>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="icon-sm" aria-label={`Actions for ${agent.name}`}>
            <MoreHorizontal aria-hidden="true" />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" className="min-w-52">
          {!revoked ? (
            <>
              <DropdownMenuItem disabled={!canAdmin} title={adminHint} onSelect={() => setPanel("test")}>
                <Plug aria-hidden="true" /> Test connection
              </DropdownMenuItem>
              <DropdownMenuItem onSelect={() => setPanel("connect")}>
                <Terminal aria-hidden="true" /> How to connect
              </DropdownMenuItem>
              <DropdownMenuSeparator />
              <DropdownMenuItem disabled={!canAdmin} title={adminHint} onSelect={() => setPanel("edit")}>
                <Pencil aria-hidden="true" /> Edit name and groups
              </DropdownMenuItem>
              <DropdownMenuItem onSelect={() => setPanel("keys")}>
                <KeyRound aria-hidden="true" /> MCP keys
              </DropdownMenuItem>
              <DropdownMenuItem disabled={!canAdmin} title={adminHint} onSelect={() => setPanel("rotate")}>
                <RefreshCw aria-hidden="true" /> Rotate secret
              </DropdownMenuItem>
              <DropdownMenuSeparator />
            </>
          ) : null}
          <DropdownMenuItem asChild>
            <Link href={`/app/audit?agent_id=${encodeURIComponent(agent.id)}`}>
              <Activity aria-hidden="true" /> Activity
            </Link>
          </DropdownMenuItem>
          {onUnmanage && !revoked ? (
            <DropdownMenuItem onSelect={onUnmanage}>
              <FileX2 aria-hidden="true" /> Stop managing in code
            </DropdownMenuItem>
          ) : null}
          {!revoked ? (
            <DropdownMenuItem variant="destructive" disabled={!canAdmin} title={adminHint} onSelect={() => setPanel("revoke")}>
              <Trash2 aria-hidden="true" /> Revoke
            </DropdownMenuItem>
          ) : null}
          {!canAdmin && !revoked ? <p className="px-2 py-1.5 text-xs text-muted">Changes need the admin role.</p> : null}
        </DropdownMenuContent>
      </DropdownMenu>

      <Dialog open={panel === "test"} onOpenChange={(o) => !o && close()}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Test {agent.name}</DialogTitle>
            <DialogDescription>The gateway connects as this agent and lists its tools. The secret is not checked: only its hash is kept.</DialogDescription>
          </DialogHeader>
          <TestConnection agentId={agent.id} canSearch={agent.grants.includes("search_documents")} />
        </DialogContent>
      </Dialog>

      <ConnectDialog agent={agent} urls={urls} open={panel === "connect"} onClose={close} onMakeKey={() => setPanel("keys")} />
      {panel === "edit" ? <EditDialog agent={agent} workspaceGroups={workspaceGroups} onClose={close} /> : null}
      {panel === "keys" ? (
        <KeysDialog
          agent={agent}
          canAdmin={canAdmin}
          onClose={close}
          onCreated={(r) => {
            close();
            setRevealed(r);
          }}
        />
      ) : null}
      {panel === "rotate" ? (
        <RotateDialog
          agent={agent}
          onClose={close}
          onRotated={(r) => {
            close();
            setRevealed(r);
          }}
        />
      ) : null}
      <RevokeDialog agent={agent} open={panel === "revoke"} onClose={close} />
      <SecretDialog revealed={revealed} tracebaseUrl={tracebaseUrl} onDone={() => setRevealed(null)} />
    </>
  );
}

function ConnectDialog({
  agent,
  urls,
  open,
  onClose,
  onMakeKey,
}: {
  agent: AgentRow;
  urls: ConnectUrls;
  open: boolean;
  onClose: () => void;
  onMakeKey: () => void;
}) {
  const snippets = buildSnippets(urls, { clientId: agent.client_id });
  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[calc(100dvh-2rem)] grid-cols-[minmax(0,1fr)] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>Connect {agent.name}</DialogTitle>
          <DialogDescription>
            The secret and keys were shown once, so these have placeholders. Lost them? Rotate the secret or{" "}
            <button type="button" onClick={onMakeKey} className="text-accent underline-offset-4 hover:underline">
              create a new MCP key
            </button>
            .
          </DialogDescription>
        </DialogHeader>
        <Tabs defaultValue="claude_code">
          <TabsList className="overflow-x-auto">
            {CLIENTS.map((c) => (
              <TabsTrigger key={c.id} value={c.id}>
                {c.label}
              </TabsTrigger>
            ))}
          </TabsList>
          {CLIENTS.map((c) => (
            <TabsContent key={c.id} value={c.id}>
              <CodeBlock label={c.label} code={snippets[c.id]} />
            </TabsContent>
          ))}
        </Tabs>
        <details className="text-13 text-muted">
          <summary className="cursor-pointer hover:text-fg">How it works</summary>
          <p className="mt-2">
            Scripts trade the client id and secret at <span className="font-mono">{urls.token_url}</span> for a token that lasts a few
            minutes and call <span className="font-mono">{urls.mcp_url}</span>. Desktop clients send an MCP key to{" "}
            <span className="font-mono">{urls.mcp_key_url}</span> instead. Either way the agent sees only its granted tools, and every
            call is checked and audited.
          </p>
        </details>
      </DialogContent>
    </Dialog>
  );
}

function EditDialog({
  agent,
  workspaceGroups,
  onClose,
}: {
  agent: AgentRow;
  workspaceGroups: readonly string[];
  onClose: () => void;
}) {
  const [name, setName] = useState(agent.name);
  const [description, setDescription] = useState(agent.description);
  const [groups, setGroups] = useState(agent.groups.join(", "));
  const [error, setError] = useState<string | null>(null);
  const [pending, start] = useTransition();
  const ids = { name: useId(), description: useId(), groups: useId() };

  function save(event: React.FormEvent) {
    event.preventDefault();
    start(async () => {
      const res = await updateAgent(agent.id, { name: name.trim(), description: description.trim(), groups: parseGroups(groups) });
      if (res.ok) onClose();
      else setError(res.error);
    });
  }

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <form onSubmit={save} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>Edit {agent.name}</DialogTitle>
            <DialogDescription>The id, grants and credentials stay the same.</DialogDescription>
          </DialogHeader>
          <ManagedEditNote managed={agent.managed} />
          <div className="grid gap-1.5">
            <Label htmlFor={ids.name}>Name</Label>
            <Input id={ids.name} value={name} onChange={(e) => setName(e.target.value)} maxLength={80} required autoComplete="off" />
          </div>
          <div className="grid gap-1.5">
            <Label htmlFor={ids.description}>Description</Label>
            <Input id={ids.description} value={description} onChange={(e) => setDescription(e.target.value)} maxLength={500} autoComplete="off" />
          </div>
          <div className="grid gap-1.5">
            <Label htmlFor={ids.groups}>Document groups</Label>
            <Input
              id={ids.groups}
              value={groups}
              onChange={(e) => setGroups(e.target.value)}
              placeholder="hr, finance"
              autoComplete="off"
              aria-describedby={`${ids.groups}-hint`}
            />
            <p id={`${ids.groups}-hint`} className="text-xs text-muted">
              Comma separated, at most 20. It reads documents restricted to any of these groups, from its next call.
            </p>
            <GroupChoices value={groups} onChange={setGroups} known={workspaceGroups} describedBy={`${ids.groups}-hint`} />
          </div>
          <p role="alert" className="text-sm text-danger empty:hidden">
            {error}
          </p>
          <DialogFooter>
            <Button type="button" onClick={onClose} disabled={pending}>
              Cancel
            </Button>
            <Button type="submit" variant="primary" disabled={pending}>
              {pending ? <Spinner /> : null}
              Save
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

const KEY_DAYS = [30, 90, 365] as const;

function KeysDialog({
  agent,
  canAdmin,
  onClose,
  onCreated,
}: {
  agent: AgentRow;
  canAdmin: boolean;
  onClose: () => void;
  onCreated: (r: Revealed) => void;
}) {
  const [keys, setKeys] = useState<McpKeyRow[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [name, setName] = useState("");
  const [days, setDays] = useState<number>(90);
  const [pending, start] = useTransition();
  const ids = { name: useId(), days: useId() };

  useEffect(() => {
    let live = true;
    listAgentMcpKeys(agent.id).then((res) => {
      if (!live) return;
      if (res.ok) setKeys(res.data);
      else setError(res.error);
    });
    return () => {
      live = false;
    };
  }, [agent.id]);

  function create(event: React.FormEvent) {
    event.preventDefault();
    start(async () => {
      const res = await createMcpKey(agent.id, { name, days });
      if (!res.ok) {
        setError(res.error);
        return;
      }
      onCreated({
        kind: "key",
        agentId: agent.id,
        agentName: agent.name,
        clientId: agent.client_id,
        mcpKey: res.data.mcpKey,
        connect: res.data.connect,
        grants: agent.grants,
      });
    });
  }

  function revoke(key: McpKeyRow) {
    start(async () => {
      const res = await revokeMcpKey(agent.id, key.id);
      if (!res.ok) {
        setError(res.error);
        return;
      }
      setKeys((cur) => cur?.map((k) => (k.id === key.id ? res.data : k)) ?? null);
    });
  }

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="grid-cols-[minmax(0,1fr)] sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>MCP keys for {agent.name}</DialogTitle>
          <DialogDescription>
            For clients that send a fixed header (Claude Code, Cursor, Claude Desktop). A key works only on MCP, stops the moment it is
            revoked, and expires on its own.
          </DialogDescription>
        </DialogHeader>
        {keys === null && !error ? <Spinner /> : null}
        {keys && keys.length === 0 ? <p className="text-13 text-muted">No keys yet.</p> : null}
        {keys && keys.length > 0 ? (
          <ul className="grid divide-y divide-line rounded-md border border-line">
            {keys.map((k) => {
              const left = daysLeft(k.expires_at);
              const state = k.revoked_at ? "Revoked" : left < 0 ? "Expired" : `${left} days left`;
              return (
                <li key={k.id} className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-13">
                  <span className="grid">
                    <span className="text-fg">
                      {k.name} <span className="font-mono text-xs text-muted">…{k.last4}</span>
                    </span>
                    <span className="text-xs text-muted">
                      {state} · {k.last_used_at ? `last used ${formatTimestamp(k.last_used_at)}` : "never used"}
                    </span>
                  </span>
                  {!k.revoked_at && left >= 0 ? (
                    <Button size="sm" variant="danger" disabled={!canAdmin || pending} onClick={() => revoke(k)}>
                      Revoke<span className="sr-only"> key {k.name}</span>
                    </Button>
                  ) : null}
                </li>
              );
            })}
          </ul>
        ) : null}
        <p role="alert" className="text-sm text-danger empty:hidden">
          {error}
        </p>
        {canAdmin ? (
          <form onSubmit={create} className="grid gap-3 border-t border-line pt-4 sm:grid-cols-[1fr_auto_auto] sm:items-end">
            <div className="grid gap-1.5">
              <Label htmlFor={ids.name}>New key name</Label>
              <Input id={ids.name} value={name} onChange={(e) => setName(e.target.value)} placeholder="My laptop" maxLength={80} autoComplete="off" />
            </div>
            <div className="grid gap-1.5">
              <Label htmlFor={ids.days}>Lasts</Label>
              <select
                id={ids.days}
                value={days}
                onChange={(e) => setDays(Number(e.target.value))}
                className="h-8 rounded-sm border border-line-strong bg-surface px-2 text-sm text-fg"
              >
                {KEY_DAYS.map((d) => (
                  <option key={d} value={d}>
                    {d} days
                  </option>
                ))}
              </select>
            </div>
            <Button type="submit" variant="primary" disabled={pending}>
              {pending ? <Spinner /> : null}
              Create key
            </Button>
          </form>
        ) : (
          <p className="text-xs text-muted">Creating and revoking keys needs the admin role.</p>
        )}
      </DialogContent>
    </Dialog>
  );
}

function RotateDialog({ agent, onClose, onRotated }: { agent: AgentRow; onClose: () => void; onRotated: (r: Revealed) => void }) {
  const [overlap, setOverlap] = useState<"keep" | "now">("keep");
  const [error, setError] = useState<string | null>(null);
  const [pending, start] = useTransition();

  function rotate() {
    start(async () => {
      const res = await rotateSecret(agent.id, overlap === "now" ? 0 : undefined);
      if (!res.ok) {
        setError(res.error);
        return;
      }
      onRotated({
        kind: "rotated",
        agentId: agent.id,
        agentName: agent.name,
        clientId: agent.client_id,
        clientSecret: res.data.clientSecret,
        oldSecretValidUntil: res.data.oldSecretValidUntil,
        connect: res.data.connect,
        grants: agent.grants,
      });
    });
  }

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Rotate the secret of {agent.name}</DialogTitle>
          <DialogDescription>
            A new secret replaces the old one. The agent keeps its id, grants, MCP keys and history.
          </DialogDescription>
        </DialogHeader>
        <fieldset className="grid gap-2 text-13">
          <legend className="sr-only">When the old secret stops working</legend>
          <label className="flex items-start gap-2">
            <input type="radio" name="overlap" checked={overlap === "keep"} onChange={() => setOverlap("keep")} className="mt-1 accent-fg" />
            <span>
              <span className="text-fg">Keep the old secret working for a few minutes</span>
              <span className="block text-muted">Time to update the agent without downtime.</span>
            </span>
          </label>
          <label className="flex items-start gap-2">
            <input type="radio" name="overlap" checked={overlap === "now"} onChange={() => setOverlap("now")} className="mt-1 accent-fg" />
            <span>
              <span className="text-fg">Stop the old secret now</span>
              <span className="block text-muted">For a leaked secret. Tokens already issued still last a few minutes.</span>
            </span>
          </label>
        </fieldset>
        <p role="alert" className="text-sm text-danger empty:hidden">
          {error}
        </p>
        <DialogFooter>
          <Button type="button" onClick={onClose} disabled={pending}>
            Cancel
          </Button>
          <Button type="button" variant="primary" onClick={rotate} disabled={pending}>
            {pending ? <Spinner /> : null}
            Rotate secret
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function RevokeDialog({ agent, open, onClose }: { agent: AgentRow; open: boolean; onClose: () => void }) {
  const [state, formAction, pending] = useActionState<ActionState, FormData>(async (prev, form) => {
    const next = await revokeAgent(prev, form);
    if (!next.error) onClose();
    return next;
  }, { error: null });
  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <form action={formAction} className="grid gap-4">
          <input type="hidden" name="agent_id" value={agent.id} />
          <DialogHeader>
            <DialogTitle>Revoke {agent.name}?</DialogTitle>
            <DialogDescription>
              Its next call fails, and so does every MCP key it has. This can&apos;t be undone; its audit rows stay.
            </DialogDescription>
          </DialogHeader>
          <ManagedRemoveNote managed={agent.managed} what="agent" />
          <p role="alert" className="text-sm text-danger empty:hidden">
            {state.error}
          </p>
          <DialogFooter>
            <Button type="button" onClick={onClose} disabled={pending}>
              Keep
            </Button>
            <Button type="submit" variant="danger" disabled={pending}>
              {pending ? "Revoking…" : "Revoke"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
