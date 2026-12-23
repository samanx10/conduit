"use client";

import { Check, UserPlus, X } from "lucide-react";
import { useActionState, useEffect, useId, useRef, useState } from "react";
import { toast } from "sonner";

import {
  addToGroup,
  cancelInvitation,
  changeMemberRole,
  createGroup,
  deleteGroup,
  inviteMember,
  removeFromGroup,
  removeMember,
  resendInvitation,
  transferWorkspace,
} from "@/app/app/settings/member-actions";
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
import type { ActionState, FormAction } from "@/lib/action-state";
import { submitKeepingValues } from "@/lib/form-submit";
import { ASSIGNABLE_ROLES, MAX_GROUP_NAME, ROLE_HINTS, ROLE_LABELS } from "@/lib/members";
import { cn } from "@/lib/utils";

const INITIAL: ActionState = { error: null };

/** Runs a server action from a form and toasts once it succeeds. */
function useToastingAction(action: FormAction, success: string) {
  const [state, formAction, pending] = useActionState(async (prev: ActionState, form: FormData) => {
    const next = await action(prev, form);
    if (!next.error) toast.success(success);
    return next;
  }, INITIAL);
  return [state, formAction, pending] as const;
}

export function InviteForm() {
  const formRef = useRef<HTMLFormElement>(null);
  const [role, setRole] = useState<(typeof ASSIGNABLE_ROLES)[number]>("member");
  // After a send the form resets to its defaults and the role (with its hint)
  // goes back to Member. A refused send keeps what was typed and chosen.
  const [state, formAction, pending] = useActionState(async (prev: ActionState, form: FormData) => {
    const next = await inviteMember(prev, form);
    if (!next.error) {
      toast.success("Invitation sent");
      formRef.current?.reset();
      setRole("member");
    }
    return next;
  }, INITIAL);
  return (
    <form ref={formRef} onSubmit={submitKeepingValues(formAction)} className="flex flex-wrap items-end gap-2" noValidate>
      <div className="flex min-w-56 flex-1 flex-col gap-1.5">
        <Label htmlFor="invite-email">Email</Label>
        <Input
          id="invite-email"
          name="email"
          type="email"
          required
          autoComplete="off"
          placeholder="priya@example.com"
          aria-invalid={state.error ? true : undefined}
          aria-describedby="invite-error"
        />
      </div>
      <div className="flex flex-col gap-1.5">
        <Label htmlFor="invite-role">Role</Label>
        <select
          id="invite-role"
          name="role"
          value={role}
          onChange={(e) => setRole(e.target.value as typeof role)}
          className={cn(fieldStyles, "h-8 w-32")}
          aria-describedby="invite-role-hint"
        >
          {ASSIGNABLE_ROLES.map((r) => (
            <option key={r} value={r}>
              {ROLE_LABELS[r]}
            </option>
          ))}
        </select>
      </div>
      <Button type="submit" variant="primary" disabled={pending}>
        <UserPlus aria-hidden="true" />
        {pending ? "Sending…" : "Send invite"}
      </Button>
      <p id="invite-role-hint" className="w-full text-xs text-muted">
        {ROLE_LABELS[role]}: {ROLE_HINTS[role]}
      </p>
      <p id="invite-error" role="alert" className="w-full text-sm text-danger empty:hidden">
        {state.error}
      </p>
    </form>
  );
}

export function RoleSelect({ memberId, role, name }: { memberId: string; role: "member" | "admin"; name: string }) {
  const [state, formAction, pending] = useToastingAction(changeMemberRole, `Role changed for ${name}`);
  const formRef = useRef<HTMLFormElement>(null);
  const id = useId();
  return (
    <form ref={formRef} action={formAction} className="flex flex-col items-start gap-1">
      <input type="hidden" name="member" value={memberId} />
      <label htmlFor={id} className="sr-only">
        Role for {name}
      </label>
      <select
        id={id}
        name="role"
        defaultValue={role}
        disabled={pending}
        onChange={() => formRef.current?.requestSubmit()}
        className={cn(fieldStyles, "h-7 w-28 text-13")}
      >
        {ASSIGNABLE_ROLES.map((r) => (
          <option key={r} value={r}>
            {ROLE_LABELS[r]}
          </option>
        ))}
      </select>
      <p role="alert" className="text-xs text-danger empty:hidden">
        {state.error}
      </p>
    </form>
  );
}

/**
 * A button that asks once more inline before it runs: "Remove Priya? Remove /
 * Cancel". Focus moves to the confirm button and back on cancel.
 */
export function ConfirmButton({
  action,
  fields,
  label,
  confirmLabel,
  question,
  success,
  pendingLabel,
}: {
  action: FormAction;
  fields: Record<string, string>;
  label: string;
  confirmLabel: string;
  question: string;
  success: string;
  pendingLabel: string;
}) {
  const [asking, setAsking] = useState(false);
  const [state, formAction, pending] = useToastingAction(action, success);
  const confirmRef = useRef<HTMLButtonElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (asking) confirmRef.current?.focus();
  }, [asking]);
  if (!asking) {
    return (
      <div className="flex flex-col items-end gap-1">
        <Button ref={triggerRef} type="button" variant="ghost" size="sm" onClick={() => setAsking(true)}>
          {label}
        </Button>
        <p role="alert" className="text-xs text-danger empty:hidden">
          {state.error}
        </p>
      </div>
    );
  }
  return (
    <form action={formAction} className="flex flex-wrap items-center justify-end gap-2">
      {Object.entries(fields).map(([k, v]) => (
        <input key={k} type="hidden" name={k} value={v} />
      ))}
      <span className="text-xs text-muted">{question}</span>
      <Button ref={confirmRef} type="submit" variant="danger" size="sm" disabled={pending}>
        {pending ? pendingLabel : confirmLabel}
      </Button>
      <Button
        type="button"
        variant="ghost"
        size="sm"
        onClick={() => {
          setAsking(false);
          requestAnimationFrame(() => triggerRef.current?.focus());
        }}
      >
        Cancel
      </Button>
    </form>
  );
}

export function RemoveMemberButton({ memberId, name, self }: { memberId: string; name: string; self: boolean }) {
  return (
    <ConfirmButton
      action={removeMember}
      fields={{ member: memberId }}
      label={self ? "Leave" : "Remove"}
      confirmLabel={self ? "Leave workspace" : "Remove"}
      question={self ? "Leave this workspace?" : `Remove ${name}?`}
      success={self ? "You left the workspace" : `${name} removed`}
      pendingLabel={self ? "Leaving…" : "Removing…"}
    />
  );
}

export function TransferOwnershipButton({ memberId, name, email }: { memberId: string; name: string; email: string }) {
  const [open, setOpen] = useState(false);
  const [state, formAction, pending] = useActionState(async (prev: ActionState, form: FormData) => {
    const next = await transferWorkspace(prev, form);
    if (!next.error) {
      setOpen(false);
      toast.success(`${name} now owns this workspace. You're an admin.`);
    }
    return next;
  }, INITIAL);
  const inputId = useId();
  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>
        <Button type="button" variant="ghost" size="sm">
          Make owner
        </Button>
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Transfer ownership to {name}?</DialogTitle>
          <DialogDescription>
            {name} becomes the owner and you become an admin. Only the owner can delete the workspace or hand it on
            again, so you can&apos;t undo this yourself.
          </DialogDescription>
        </DialogHeader>
        <form action={formAction} className="flex flex-col gap-3">
          <input type="hidden" name="member" value={memberId} />
          <Label htmlFor={inputId}>
            Type <span className="font-mono text-xs">{email}</span> to confirm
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
              {pending ? "Transferring…" : "Transfer ownership"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

export function InvitationActions({ id, email }: { id: string; email: string }) {
  const [resendState, resend, resending] = useToastingAction(resendInvitation, `Invitation sent again to ${email}`);
  return (
    <div className="flex flex-wrap items-center justify-end gap-1">
      <form action={resend}>
        <input type="hidden" name="invitation" value={id} />
        <Button type="submit" variant="ghost" size="sm" disabled={resending}>
          {resending ? "Sending…" : "Resend"}
        </Button>
      </form>
      <ConfirmButton
        action={cancelInvitation}
        fields={{ invitation: id }}
        label="Withdraw"
        confirmLabel="Withdraw"
        question={`Withdraw the invite to ${email}?`}
        success="Invitation withdrawn"
        pendingLabel="Withdrawing…"
      />
      <p role="alert" className="w-full text-right text-xs text-danger empty:hidden">
        {resendState.error}
      </p>
    </div>
  );
}

// --- Groups --------------------------------------------------------------

export function CreateGroupForm() {
  const formRef = useRef<HTMLFormElement>(null);
  const [state, formAction, pending] = useActionState(async (prev: ActionState, form: FormData) => {
    const next = await createGroup(prev, form);
    if (!next.error) {
      toast.success("Group created");
      formRef.current?.reset();
    }
    return next;
  }, INITIAL);
  return (
    <form ref={formRef} onSubmit={submitKeepingValues(formAction)} className="flex flex-wrap items-end gap-2" noValidate>
      <div className="flex min-w-56 flex-1 flex-col gap-1.5">
        <Label htmlFor="group-name">Group name</Label>
        <Input
          id="group-name"
          name="name"
          required
          maxLength={MAX_GROUP_NAME}
          autoComplete="off"
          placeholder="HR"
          aria-describedby="group-error"
        />
      </div>
      <Button type="submit" disabled={pending}>
        {pending ? "Creating…" : "Create group"}
      </Button>
      <p id="group-error" role="alert" className="w-full text-sm text-danger empty:hidden">
        {state.error}
      </p>
    </form>
  );
}

export function AddToGroupForm({
  groupId,
  groupName,
  candidates,
}: {
  groupId: string;
  groupName: string;
  candidates: { memberId: string; label: string }[];
}) {
  const [state, formAction, pending] = useToastingAction(addToGroup, `Added to ${groupName}`);
  const id = useId();
  if (candidates.length === 0) return <p className="text-xs text-muted">Everyone in the workspace is in this group.</p>;
  return (
    <form action={formAction} className="flex flex-wrap items-center gap-2">
      <input type="hidden" name="group" value={groupId} />
      <label htmlFor={id} className="sr-only">
        Add someone to {groupName}
      </label>
      <select id={id} name="member" defaultValue="" className={cn(fieldStyles, "h-7 w-52 text-13")} required>
        <option value="" disabled>
          Add someone…
        </option>
        {candidates.map((c) => (
          <option key={c.memberId} value={c.memberId}>
            {c.label}
          </option>
        ))}
      </select>
      <Button type="submit" size="sm" disabled={pending}>
        <Check aria-hidden="true" />
        {pending ? "Adding…" : "Add"}
      </Button>
      <p role="alert" className="w-full text-xs text-danger empty:hidden">
        {state.error}
      </p>
    </form>
  );
}

export function GroupMemberChip({ groupId, groupName, memberId, label }: { groupId: string; groupName: string; memberId: string; label: string }) {
  const [state, formAction, pending] = useToastingAction(removeFromGroup, `Removed from ${groupName}`);
  return (
    <form action={formAction} className="inline-flex">
      <input type="hidden" name="group" value={groupId} />
      <input type="hidden" name="member" value={memberId} />
      <span className="inline-flex h-6 items-center gap-1 rounded-xs border border-line-strong pr-0.5 pl-2 text-xs text-fg">
        {label}
        <button
          type="submit"
          disabled={pending}
          aria-label={`Remove ${label} from ${groupName}`}
          title={state.error ?? undefined}
          className="grid size-5 place-items-center rounded-xs text-muted hover:bg-raised hover:text-fg focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50"
        >
          <X className="size-3" aria-hidden="true" />
        </button>
      </span>
    </form>
  );
}

export function DeleteGroupButton({ groupId, name }: { groupId: string; name: string }) {
  return (
    <ConfirmButton
      action={deleteGroup}
      fields={{ group: groupId }}
      label="Delete group"
      confirmLabel="Delete"
      question={`Delete ${name}? Documents shared only with it stay hidden until someone changes who can see them.`}
      success={`${name} deleted`}
      pendingLabel="Deleting…"
    />
  );
}
