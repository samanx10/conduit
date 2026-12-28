"use client";

import { FileX2, Pencil, Power, RefreshCw, Trash2 } from "lucide-react";
import { useRef, useState, useTransition } from "react";

import { type Auth, removeServer, syncServer, unmanageServer, updateServer } from "@/app/app/upstream-actions";
import { DemoLock } from "@/components/app/DemoLock";
import { ManagedBadge, ManagedEditNote, ManagedRemoveNote, UnmanageDialog } from "@/components/app/governance/Managed";
import { AuthChoice, Field } from "@/components/app/tools/ConnectionFields";
import { UpstreamSignIn } from "@/components/app/tools/UpstreamSignIn";
import { useCan } from "@/components/app/WorkspaceProvider";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog";
import { Spinner } from "@/components/ui/spinner";
import { syncSummary, type Upstream } from "@/lib/upstreams";

export function ServerActions({ server }: { server: Upstream }) {
  const canAdmin = useCan("admin");
  const [panel, setPanel] = useState<"edit" | "remove" | "unmanage" | null>(null);
  const [message, setMessage] = useState<{ error: boolean; text: string } | null>(null);
  const [busy, setBusy] = useState<"sync" | "power" | null>(null);
  const [pending, start] = useTransition();
  const badge = useRef<HTMLButtonElement>(null);
  const close = () => setPanel(null);
  const oauth = server.auth_kind === "oauth";
  const runner = server.transport === "runner";
  const localOrOAuth = runner || oauth;
  const needsSignIn = oauth && (!server.has_credential || server.status === "auth_failed");
  const canSync = !runner && !needsSignIn;

  function sync() {
    setBusy("sync");
    start(async () => {
      setMessage(null);
      const res = await syncServer(server.id);
      setMessage(res.ok ? (res.synced ? { error: false, text: syncSummary(res.synced) } : null) : { error: true, text: res.error });
      setBusy(null);
    });
  }

  function toggle() {
    setBusy("power");
    start(async () => {
      setMessage(null);
      const res = await updateServer(server.id, { enabled: !server.enabled });
      if (!res.ok) setMessage({ error: true, text: res.error });
      setBusy(null);
    });
  }

  return (
    <div className="flex flex-col gap-2">
      {server.managed ? (
        <ManagedBadge ref={badge} managed={server.managed} subject={server.name}>
          {canAdmin ? (
            <Button size="sm" onClick={() => setPanel("unmanage")}>
              <FileX2 aria-hidden="true" />
              Stop managing in code
            </Button>
          ) : null}
        </ManagedBadge>
      ) : null}
      <DemoLock min="admin">
        <div className="flex flex-wrap gap-2">
          {oauth && canAdmin && server.enabled ? <UpstreamSignIn id={server.id} reconnect={server.has_credential} /> : null}
          {canSync ? (
            <Button onClick={sync} disabled={pending || !server.enabled} title={server.enabled ? undefined : "Switch it on to sync"}>
              {busy === "sync" ? <Spinner aria-hidden="true" /> : <RefreshCw aria-hidden="true" />}
              Sync now
            </Button>
          ) : null}
          <Dialog open={panel === "edit"} onOpenChange={(o) => setPanel(o ? "edit" : null)}>
            <DialogTrigger asChild>
              <Button>
                <Pencil aria-hidden="true" />
                {localOrOAuth ? "Rename" : "Edit connection"}
              </Button>
            </DialogTrigger>
            <DialogContent className="max-h-[calc(100dvh-2rem)] grid-cols-[minmax(0,1fr)] overflow-y-auto">
              <EditForm server={server} onClose={close} />
            </DialogContent>
          </Dialog>
          <Button onClick={toggle} disabled={pending}>
            {busy === "power" ? <Spinner aria-hidden="true" /> : <Power aria-hidden="true" />}
            {server.enabled ? "Switch off" : "Switch on"}
          </Button>
          <Dialog open={panel === "remove"} onOpenChange={(o) => setPanel(o ? "remove" : null)}>
            <DialogTrigger asChild>
              <Button variant="danger">
                <Trash2 aria-hidden="true" />
                Remove
              </Button>
            </DialogTrigger>
            <DialogContent>
              <RemoveForm server={server} onClose={close} />
            </DialogContent>
          </Dialog>
        </div>
      </DemoLock>
      <p role="status" className={message?.error ? "text-13 text-fail" : "text-13 text-muted"}>
        {message?.text}
      </p>

      <UnmanageDialog
        open={panel === "unmanage"}
        onClose={close}
        subject={server.name}
        action={unmanageServer}
        fields={{ id: server.id }}
        returnFocus={badge}
      />
    </div>
  );
}

function EditForm({ server, onClose }: { server: Upstream; onClose: () => void }) {
  const [name, setName] = useState(server.name);
  const [url, setUrl] = useState(server.url);
  const [kind, setKind] = useState(server.auth_kind);
  const [header, setHeader] = useState(server.auth_header ?? "Authorization");
  const [value, setValue] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [pending, start] = useTransition();
  const nameOnly = server.transport === "runner" || server.auth_kind === "oauth";
  const headerKept = server.has_credential && kind === "header" && header.trim() === server.auth_header;

  function submit(event: React.FormEvent) {
    event.preventDefault();
    let auth: Auth | undefined;
    if (kind === "none" && server.auth_kind !== "none") auth = { kind };
    if (kind === "header" && value.trim()) auth = { kind, header: header.trim(), value: value.trim() };
    if (kind === "header" && !auth && (server.auth_kind === "none" || header.trim() !== server.auth_header)) {
      setError("Enter the header's value.");
      return;
    }
    start(async () => {
      setError(null);
      const res = await updateServer(server.id, nameOnly ? { name: name.trim() } : { name: name.trim(), url: url.trim(), auth });
      if (res.ok) onClose();
      else setError(res.error);
    });
  }

  return (
    <form onSubmit={submit} className="grid gap-4">
      <DialogHeader>
        <DialogTitle>{nameOnly ? "Rename server" : "Edit connection"}</DialogTitle>
        <DialogDescription>
          {nameOnly ? "The short name and tool names stay the same." : "Conduit reads the tools again after a change to the URL or sign-in."}
        </DialogDescription>
      </DialogHeader>
      <ManagedEditNote managed={server.managed} />
      <Field label="Name" required value={name} onChange={(e) => setName(e.target.value)} maxLength={80} />
      {nameOnly ? null : (
        <>
          <Field
            label="URL"
            type="url"
            required
            value={url}
            onChange={(e) => setUrl(e.target.value)}
            hint={server.has_credential ? "Moving to another host needs the credential again." : undefined}
          />
          <AuthChoice value={kind} onChange={setKind} options={["none", "header"]} />
          {kind === "header" ? (
            <>
              <Field label="Header" required value={header} onChange={(e) => setHeader(e.target.value)} />
              <Field
                label={headerKept ? "New value (optional)" : "Value"}
                type="password"
                value={value}
                onChange={(e) => setValue(e.target.value)}
                hint={headerKept ? "Leave empty to keep the stored one." : "The whole value, such as Bearer followed by the key."}
              />
            </>
          ) : null}
        </>
      )}
      <p role="alert" className="text-13 text-fail empty:hidden">
        {error}
      </p>
      <DialogFooter>
        <Button type="button" onClick={onClose} disabled={pending}>
          Cancel
        </Button>
        <Button type="submit" variant="primary" disabled={pending}>
          {pending ? <Spinner aria-hidden="true" /> : null}
          {pending ? "Saving…" : nameOnly ? "Save name" : "Save connection"}
        </Button>
      </DialogFooter>
    </form>
  );
}

function RemoveForm({ server, onClose }: { server: Upstream; onClose: () => void }) {
  const [error, setError] = useState<string | null>(null);
  const [pending, start] = useTransition();
  return (
    <div className="grid gap-4">
      <DialogHeader>
        <DialogTitle>Remove {server.name}?</DialogTitle>
        <DialogDescription>
          Its tools, the grants and approval rules for them, and the stored credential are deleted. Agents lose them at once. Past
          calls stay in the audit log. This can&apos;t be undone.
        </DialogDescription>
      </DialogHeader>
      <ManagedRemoveNote managed={server.managed} what="server" />
      <p role="alert" className="text-13 text-fail empty:hidden">
        {error}
      </p>
      <DialogFooter>
        <Button type="button" onClick={onClose} disabled={pending}>
          Cancel
        </Button>
        <Button
          type="button"
          variant="danger"
          disabled={pending}
          onClick={() =>
            start(async () => {
              setError(null);
              const res = await removeServer(server.id);
              if (res && !res.ok) setError(res.error);
            })
          }
        >
          {pending ? <Spinner aria-hidden="true" /> : null}
          {pending ? "Removing…" : "Remove server"}
        </Button>
      </DialogFooter>
    </div>
  );
}
