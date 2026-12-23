"use client";

import { Check, ChevronsUpDown, Mail, Plus } from "lucide-react";
import Link from "next/link";
import { useActionState, useState, useTransition } from "react";

import { newWorkspace, switchTo } from "@/app/app/actions";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { SidebarMenuButton } from "@/components/ui/sidebar";
import type { ActionState } from "@/lib/action-state";
import { MAX_WORKSPACE_NAME, ROLE_LABELS } from "@/lib/members";
import type { WorkspaceRole } from "@/lib/workspace-role";
import { submitKeepingValues } from "@/lib/form-submit";

export type SwitcherWorkspace = { id: string; name: string; role: WorkspaceRole };
export type SwitcherInvite = { id: string; name: string };

const INITIAL: ActionState = { error: null };

/**
 * The sidebar footer's workspace menu (Phase 8 W1 item 2): the active
 * workspace and your role in it, the other workspaces you belong to, open
 * invitations, and "New workspace". Demo sign-ins see the demo workspace only.
 */
export function WorkspaceSwitcher({
  current,
  workspaces,
  invites,
  isDemo,
}: {
  current: SwitcherWorkspace | null;
  workspaces: SwitcherWorkspace[];
  invites: SwitcherInvite[];
  isDemo: boolean;
}) {
  const [creating, setCreating] = useState(false);
  const [switchState, switchAction] = useActionState(switchTo, INITIAL);
  const [switching, startSwitch] = useTransition();
  const [createState, createAction, createPending] = useActionState(newWorkspace, INITIAL);

  const label = current?.name ?? "No workspace";
  const detail = isDemo ? "Read-only demo" : current ? ROLE_LABELS[current.role] : "Create or join one";

  return (
    <>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <SidebarMenuButton size="lg" className="data-[state=open]:bg-sidebar-accent" aria-label={`Workspace: ${label}. Switch workspace`}>
            <span
              aria-hidden="true"
              className="grid size-8 shrink-0 place-items-center rounded-lg border border-line bg-surface font-mono text-2xs text-fg"
            >
              {initials(label)}
            </span>
            <span className="grid flex-1 text-left leading-tight">
              <span className="truncate text-sm text-fg">{label}</span>
              <span className="truncate text-xs text-muted">{switching ? "Switching…" : detail}</span>
            </span>
            <ChevronsUpDown className="ml-auto size-4 text-muted" aria-hidden="true" />
          </SidebarMenuButton>
        </DropdownMenuTrigger>
        <DropdownMenuContent side="top" align="start" className="w-(--radix-dropdown-menu-trigger-width) min-w-64">
          <DropdownMenuLabel className="text-xs font-normal text-muted">Workspaces</DropdownMenuLabel>
          {isDemo ? (
            <DropdownMenuItem asChild>
              <Link href="/signup">Create your own workspace</Link>
            </DropdownMenuItem>
          ) : (
            <>
              {workspaces.map((w) => (
                <DropdownMenuItem
                  key={w.id}
                  disabled={switching}
                  onSelect={() => {
                    if (w.id === current?.id) return;
                    const form = new FormData();
                    form.set("workspace", w.id);
                    startSwitch(() => switchAction(form));
                  }}
                >
                  <span className="grid flex-1 leading-tight">
                    <span className="truncate">{w.name}</span>
                    <span className="text-xs text-muted">{ROLE_LABELS[w.role]}</span>
                  </span>
                  {w.id === current?.id ? <Check className="size-4" aria-label="Current workspace" /> : null}
                </DropdownMenuItem>
              ))}
              {invites.length > 0 ? (
                <>
                  <DropdownMenuSeparator />
                  <DropdownMenuLabel className="text-xs font-normal text-muted">Invitations</DropdownMenuLabel>
                  {invites.map((i) => (
                    <DropdownMenuItem key={i.id} asChild>
                      <Link href={`/invite/${encodeURIComponent(i.id)}`}>
                        <Mail aria-hidden="true" />
                        Join {i.name}
                      </Link>
                    </DropdownMenuItem>
                  ))}
                </>
              ) : null}
              <DropdownMenuSeparator />
              <DropdownMenuItem onSelect={() => setCreating(true)}>
                <Plus aria-hidden="true" />
                New workspace
              </DropdownMenuItem>
            </>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
      {switchState.error ? (
        <p role="alert" className="px-2 text-xs text-danger">
          {switchState.error}
        </p>
      ) : null}

      <Dialog open={creating} onOpenChange={setCreating}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>New workspace</DialogTitle>
            <DialogDescription>
              A separate set of documents, agents, approvals and audit log. You&apos;ll own it, and you can switch back any
              time.
            </DialogDescription>
          </DialogHeader>
          <form onSubmit={submitKeepingValues(createAction)} className="flex flex-col gap-3">
            <Label htmlFor="new-workspace-name">Name</Label>
            <Input
              id="new-workspace-name"
              name="name"
              required
              maxLength={MAX_WORKSPACE_NAME}
              autoComplete="off"
              placeholder="Acme support"
              aria-describedby="new-workspace-error"
            />
            <p id="new-workspace-error" role="alert" className="text-sm text-danger empty:hidden">
              {createState.error}
            </p>
            <DialogFooter>
              <DialogClose asChild>
                <Button type="button" variant="ghost">
                  Cancel
                </Button>
              </DialogClose>
              <Button type="submit" variant="primary" disabled={createPending}>
                {createPending ? "Creating…" : "Create workspace"}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
    </>
  );
}

function initials(name: string): string {
  return (
    name
      .split(/\s+/)
      .map((part) => part[0])
      .join("")
      .slice(0, 2)
      .toUpperCase() || "?"
  );
}
