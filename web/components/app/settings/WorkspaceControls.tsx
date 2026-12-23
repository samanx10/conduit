"use client";

import { TriangleAlert } from "lucide-react";
import { useActionState, useId, useRef, useState } from "react";
import { toast } from "sonner";

import { CodeBlock } from "@/components/app/governance/CodeBlock";
import { CopyButton } from "@/components/app/governance/CopyButton";
import { ConfirmButton } from "@/components/app/settings/MemberControls";
import {
  type CreateKeyState,
  createApiKey,
  deleteWorkspaceAction,
  renameWorkspaceAction,
  revokeApiKey,
  setSelfApproval,
} from "@/app/app/settings/workspace-actions";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { fieldStyles, Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import type { ActionState } from "@/lib/action-state";
import { MAX_WORKSPACE_NAME } from "@/lib/members";
import { API_KEY_SCOPES, apiKeyExamples } from "@/lib/workspace-format";
import { cn } from "@/lib/utils";
import { submitKeepingValues } from "@/lib/form-submit";

const INITIAL: ActionState = { error: null };

/** Inline rename: the name with an Edit button, or the field with Save and Cancel. */
export function RenameWorkspace({ name, canEdit }: { name: string; canEdit: boolean }) {
  const [editing, setEditing] = useState(false);
  const [state, formAction, pending] = useActionState(async (prev: ActionState, form: FormData) => {
    const next = await renameWorkspaceAction(prev, form);
    if (!next.error) {
      setEditing(false);
      toast.success("Workspace renamed");
    }
    return next;
  }, INITIAL);
  if (!editing) {
    return (
      <div className="flex flex-wrap items-center gap-2">
        <span className="text-fg">{name}</span>
        {canEdit ? (
          <Button type="button" variant="ghost" size="sm" onClick={() => setEditing(true)}>
            Rename
          </Button>
        ) : null}
      </div>
    );
  }
  return (
    <form onSubmit={submitKeepingValues(formAction)} className="flex flex-wrap items-start gap-2">
      <label htmlFor="workspace-rename" className="sr-only">
        Workspace name
      </label>
      <Input
        id="workspace-rename"
        name="name"
        defaultValue={name}
        maxLength={MAX_WORKSPACE_NAME}
        required
        autoFocus
        autoComplete="off"
        className="w-64"
        aria-describedby="workspace-rename-error"
        onKeyDown={(e) => {
          if (e.key === "Escape") setEditing(false);
        }}
      />
      <Button type="submit" size="md" variant="primary" disabled={pending}>
        {pending ? "Saving…" : "Save"}
      </Button>
      <Button type="button" size="md" variant="ghost" onClick={() => setEditing(false)}>
        Cancel
      </Button>
      <p id="workspace-rename-error" role="alert" className="w-full text-sm text-danger empty:hidden">
        {state.error}
      </p>
    </form>
  );
}

export function CopyId({ id }: { id: string }) {
  return (
    <span className="inline-flex flex-wrap items-center gap-2">
      <code className="font-mono text-xs text-fg">{id}</code>
      <CopyButton value={id} label="Copy id" />
    </span>
  );
}

export function SelfApprovalToggle({ allowed }: { allowed: boolean }) {
  const formRef = useRef<HTMLFormElement>(null);
  const [state, formAction, pending] = useActionState(async (prev: ActionState, form: FormData) => {
    const next = await setSelfApproval(prev, form);
    if (!next.error) toast.success(form.get("allow_self_approval") === "on" ? "Self-approval allowed" : "Self-approval turned off");
    return next;
  }, INITIAL);
  const id = useId();
  return (
    <form ref={formRef} action={formAction} className="flex flex-col gap-1">
      <div className="flex items-start gap-2">
        <input
          id={id}
          type="checkbox"
          name="allow_self_approval"
          defaultChecked={allowed}
          disabled={pending}
          onChange={() => formRef.current?.requestSubmit()}
          className="mt-0.5 size-4 accent-[var(--color-accent)]"
          aria-describedby={`${id}-hint`}
        />
        <label htmlFor={id} className="text-sm text-fg">
          Let people approve calls from agents they created
        </label>
      </div>
      <p id={`${id}-hint`} className="pl-6 text-xs text-muted">
        Off by default: someone else has to approve, unless you&apos;re the only admin.
      </p>
      <p role="alert" className="pl-6 text-xs text-danger empty:hidden">
        {state.error}
      </p>
    </form>
  );
}

export function DeleteWorkspace({ name }: { name: string }) {
  const [state, formAction, pending] = useActionState(deleteWorkspaceAction, INITIAL);
  const inputId = useId();
  return (
    <Dialog>
      <DialogTrigger asChild>
        <Button type="button" variant="danger">
          Delete workspace
        </Button>
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Delete {name}?</DialogTitle>
          <DialogDescription>
            Every agent and API key stops working, every document is deleted, and everyone loses access. The audit and
            admin logs are kept. This can&apos;t be undone.
          </DialogDescription>
        </DialogHeader>
        <form action={formAction} className="flex flex-col gap-3">
          <Label htmlFor={inputId}>
            Type <span className="font-mono text-xs">{name}</span> to confirm
          </Label>
          <Input id={inputId} name="confirm" autoComplete="off" required aria-describedby={`${inputId}-error`} />
          <p id={`${inputId}-error`} role="alert" className="text-sm text-danger empty:hidden">
            {state.error}
          </p>
          <DialogFooter>
            <DialogClose asChild>
              <Button type="button" variant="ghost">
                Cancel
              </Button>
            </DialogClose>
            <Button type="submit" variant="danger" disabled={pending}>
              {pending ? "Deleting…" : "Delete workspace"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

// --- API keys --------------------------------------------------------------

const CREATE_INITIAL: CreateKeyState = { error: null, created: null };

/**
 * Create an admin API key. The key comes back once, is held only in this
 * component's state and is gone on the next navigation: the gateway keeps a
 * hash.
 */
export function CreateApiKeyForm({ gatewayUrl }: { gatewayUrl: string }) {
  const formRef = useRef<HTMLFormElement>(null);
  const [scope, setScope] = useState<(typeof API_KEY_SCOPES)[number]["value"]>("read");
  // A created key clears the form; a refused one keeps the name and choices.
  const [state, formAction, pending] = useActionState(async (prev: CreateKeyState, form: FormData) => {
    const next = await createApiKey(prev, form);
    if (next.created) {
      formRef.current?.reset();
      setScope("read");
    }
    return next;
  }, CREATE_INITIAL);
  const created = state.created;
  const examples = created ? apiKeyExamples(gatewayUrl, created.key) : null;
  return (
    <div className="flex flex-col gap-6">
      <form ref={formRef} onSubmit={submitKeepingValues(formAction)} className="flex flex-wrap items-end gap-2" noValidate>
        <div className="flex min-w-48 flex-1 flex-col gap-1.5">
          <Label htmlFor="key-name">Name</Label>
          <Input id="key-name" name="name" required maxLength={80} placeholder="ci-deploy" autoComplete="off" />
        </div>
        <div className="flex flex-col gap-1.5">
          <Label htmlFor="key-scope">Scope</Label>
          <select
            id="key-scope"
            name="scope"
            value={scope}
            onChange={(e) => setScope(e.target.value as typeof scope)}
            className={cn(fieldStyles, "h-8 w-28")}
            aria-describedby="key-scope-hint"
          >
            {API_KEY_SCOPES.map((s) => (
              <option key={s.value} value={s.value}>
                {s.label}
              </option>
            ))}
          </select>
        </div>
        <div className="flex flex-col gap-1.5">
          <Label htmlFor="key-expires">Expires</Label>
          <select id="key-expires" name="expires" defaultValue="90" className={cn(fieldStyles, "h-8 w-32")}>
            <option value="30">In 30 days</option>
            <option value="90">In 90 days</option>
            <option value="365">In a year</option>
            <option value="never">Never</option>
          </select>
        </div>
        <Button type="submit" variant="primary" disabled={pending}>
          {pending ? "Creating…" : "Create key"}
        </Button>
        <p id="key-scope-hint" className="w-full text-xs text-muted">
          {API_KEY_SCOPES.find((s) => s.value === scope)?.hint} Keys never manage keys, never act as the owner, and
          don&apos;t work on the agent endpoint.
        </p>
        <p role="alert" className="w-full text-sm text-danger empty:hidden">
          {state.error}
        </p>
      </form>

      {created && examples ? (
        <section aria-labelledby="new-key" className="rounded-md border border-accent-line bg-accent-soft p-4">
          <h3 id="new-key" className="flex items-center gap-2 text-sm font-medium text-fg">
            <TriangleAlert aria-hidden="true" className="size-4 text-accent" />
            Copy the key for {created.row.name} now
          </h3>
          <p className="mt-1 text-sm text-muted">This is the only time it is shown. If it is lost, revoke it and create another.</p>
          <div className="mt-3 flex flex-wrap items-center gap-2">
            <code className="rounded-xs bg-surface px-1.5 py-1 font-mono text-xs break-all text-fg">{created.key}</code>
            <CopyButton value={created.key} label="Copy key" />
          </div>
          <div className="mt-4 grid gap-4">
            <CodeBlock label="bash" code={examples.bash} />
            <CodeBlock label="PowerShell" code={examples.pwsh} />
          </div>
        </section>
      ) : null}
    </div>
  );
}

export function RevokeApiKeyButton({ id, name }: { id: string; name: string }) {
  return (
    <ConfirmButton
      action={revokeApiKey}
      fields={{ key: id }}
      label="Revoke"
      confirmLabel="Revoke"
      question={`Revoke ${name}? Scripts using it stop at once.`}
      success={`${name} revoked`}
      pendingLabel="Revoking…"
    />
  );
}
