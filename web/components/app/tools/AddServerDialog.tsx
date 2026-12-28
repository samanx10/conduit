"use client";

import { Plus } from "lucide-react";
import { useState, useTransition } from "react";

import { addServer } from "@/app/app/upstream-actions";
import { DemoLock } from "@/components/app/DemoLock";
import { AuthChoice, Field } from "@/components/app/tools/ConnectionFields";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog";
import { Spinner } from "@/components/ui/spinner";
import { type AuthKind, SLUG_PATTERN, suggestSlug } from "@/lib/upstreams";

export function AddServerButton({ hint = true }: { hint?: boolean }) {
  const [open, setOpen] = useState(false);
  return (
    <DemoLock min="admin" hint={hint}>
      <Dialog open={open} onOpenChange={setOpen}>
        {/* A trigger, so focus returns here when the dialog closes. */}
        <DialogTrigger asChild>
          <Button variant="primary">
            <Plus aria-hidden="true" />
            Add server
          </Button>
        </DialogTrigger>
        <DialogContent className="max-h-[calc(100dvh-2rem)] grid-cols-[minmax(0,1fr)] overflow-y-auto">
          <AddServerForm onCancel={() => setOpen(false)} />
        </DialogContent>
      </Dialog>
    </DemoLock>
  );
}

function AddServerForm({ onCancel }: { onCancel: () => void }) {
  const [url, setUrl] = useState("");
  const [name, setName] = useState("");
  const [typedSlug, setSlug] = useState<string | null>(null);
  const [kind, setKind] = useState<AuthKind>("none");
  const [header, setHeader] = useState("Authorization");
  const [value, setValue] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [pending, start] = useTransition();
  const slug = typedSlug ?? suggestSlug(name, url);

  function submit(event: React.FormEvent) {
    event.preventDefault();
    start(async () => {
      setError(null);
      const res = await addServer({
        url: url.trim(),
        name: name.trim(),
        slug,
        auth: kind === "header" ? { kind, header: header.trim(), value: value.trim() } : { kind },
      });
      // Success redirects to the new server.
      if (res && !res.ok) setError(res.error);
    });
  }

  return (
    <form onSubmit={submit} className="grid gap-4">
      <DialogHeader>
        <DialogTitle>Add an MCP server</DialogTitle>
        <DialogDescription>
          Conduit reads its tools. Every one waits for approval until you say it may run without asking.
        </DialogDescription>
      </DialogHeader>
      <Field label="URL" type="url" required value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://mcp.example.com/mcp" />
      <Field label="Name (optional)" value={name} onChange={(e) => setName(e.target.value)} maxLength={80} />
      <Field
        label="Short name"
        required
        value={slug}
        onChange={(e) => setSlug(e.target.value)}
        maxLength={16}
        pattern={SLUG_PATTERN.source.slice(1, -1)}
        title="Lowercase letters and digits, starting with a letter"
        hint={`Starts its tools' names, as in ${slug || "github"}__create_issue. It can't be changed later.`}
      />
      <AuthChoice value={kind} onChange={setKind} options={["none", "header", "oauth"]} />
      {kind === "header" ? (
        <>
          <Field label="Header" required value={header} onChange={(e) => setHeader(e.target.value)} />
          <Field
            label="Value"
            type="password"
            required
            value={value}
            onChange={(e) => setValue(e.target.value)}
            hint="The whole value, such as Bearer followed by the key. Stored encrypted and never shown again."
          />
        </>
      ) : null}
      {kind === "oauth" ? <p className="text-xs text-muted">Connect an account after you add the server.</p> : null}
      <p role="alert" className="text-13 text-fail empty:hidden">
        {error}
      </p>
      <DialogFooter>
        <Button type="button" onClick={onCancel} disabled={pending}>
          Cancel
        </Button>
        <Button type="submit" variant="primary" disabled={pending}>
          {pending ? <Spinner aria-hidden="true" /> : null}
          {pending ? (kind === "oauth" ? "Adding server…" : "Reading tools…") : "Add server"}
        </Button>
      </DialogFooter>
    </form>
  );
}
