"use client";

import { FileCode2, Info } from "lucide-react";
import { type ReactNode, type Ref, type RefObject, useActionState, useState } from "react";

import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import type { FormAction } from "@/lib/action-state";
import {
  driftNotice,
  hasDrift,
  type Managed,
  managedBadgeLabel,
  NEXT_APPLY,
  REMOVED_HERE,
  shortCommit,
  sourceLabel,
} from "@/lib/config-as-code";
import { formatRelative, formatTimestamp } from "@/lib/format";
import { cn } from "@/lib/utils";

/**
 * Config as code on the dashboard (ADR-011). An agent or rule applied from a
 * file says so with a quiet badge; its popover says which file, at which
 * commit, applied when. Edits here stay allowed and show as drift: a small
 * amber dot on the badge, and a notice that names the fields.
 */

/**
 * "Managed in code", a tag that opens the details. `children` goes at the
 * bottom of the popover (the "Stop managing in code" action, for admins).
 */
export function ManagedBadge({
  managed,
  subject,
  children,
  className,
  ref,
}: {
  managed: Managed;
  /** What is managed, for the trigger's accessible name: "Triage bot", "the reset_password rule". */
  subject: string;
  children?: ReactNode;
  className?: string;
  /** The trigger, so a dialog opened from the popover can give focus back to it. */
  ref?: Ref<HTMLButtonElement>;
}) {
  const drifted = hasDrift(managed);
  return (
    <Popover>
      <PopoverTrigger asChild>
        <button
          ref={ref}
          type="button"
          aria-label={managedBadgeLabel(subject, drifted)}
          className={cn(
            "inline-flex h-5 w-fit shrink-0 items-center gap-1 rounded-xs border border-line-strong px-1.5 text-xs whitespace-nowrap text-muted",
            "transition-colors duration-100 hover:border-line-hover hover:text-fg focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent",
            className,
          )}
        >
          <FileCode2 aria-hidden="true" className="size-3" />
          Managed in code
          {drifted ? <span aria-hidden="true" className="size-1.5 rounded-full bg-warn" /> : null}
        </button>
      </PopoverTrigger>
      <PopoverContent align="start" className="grid w-80 gap-3">
        <ManagedDetails managed={managed} />
        {children ? <div className="border-t border-line pt-3">{children}</div> : null}
      </PopoverContent>
    </Popover>
  );
}

function ManagedDetails({ managed }: { managed: Managed }) {
  const commit = shortCommit(managed.source?.commit);
  const notice = driftNotice(managed.drift);
  return (
    <>
      <div className="grid gap-1">
        <p className="text-13 font-medium text-fg">Managed in code</p>
        <p className="text-xs text-muted">
          A config file sets this. Changes here stay allowed and show as drift until the next apply.
        </p>
      </div>
      <dl className="grid grid-cols-[5.5rem_minmax(0,1fr)] gap-x-3 gap-y-1.5 text-xs">
        <dt className="text-muted">Key</dt>
        <dd className="font-mono break-all text-fg">{managed.key}</dd>
        {managed.source?.repo ? (
          <>
            <dt className="text-muted">Repo</dt>
            <dd className="font-mono wrap-anywhere text-fg">{managed.source.repo}</dd>
          </>
        ) : null}
        <dt className="text-muted">File</dt>
        <dd className="font-mono wrap-anywhere text-fg">
          {managed.source?.path ?? <span className="font-sans text-muted">Not recorded</span>}
        </dd>
        {commit ? (
          <>
            <dt className="text-muted">Commit</dt>
            <dd className="font-mono text-fg">
              <span title={managed.source?.commit}>{commit}</span>
              {managed.source?.dirty ? <span className="font-sans text-muted"> with uncommitted changes</span> : null}
            </dd>
          </>
        ) : null}
        <dt className="text-muted">Applied</dt>
        <dd className="text-fg">
          <AppliedAt iso={managed.applied_at} />
        </dd>
      </dl>
      {notice ? <p className="rounded-sm bg-accent-soft px-2 py-1.5 text-xs text-fg">{notice}</p> : null}
    </>
  );
}

/**
 * `3m ago` on this browser's clock, the UTC time on hover. Only rendered in
 * the open popover, never on the server, so reading the clock once is safe.
 */
function AppliedAt({ iso }: { iso: string }) {
  const [now] = useState(() => Date.now());
  return (
    <time dateTime={iso} title={formatTimestamp(iso)} className="tabular-nums">
      {formatRelative(iso, now)}
    </time>
  );
}

/**
 * The inline drift notice: which fields were changed here, in plain words,
 * and what the next apply does. Nothing when the resource matches its file.
 */
export function DriftNotice({ managed, className }: { managed: Managed | null | undefined; className?: string }) {
  const notice = driftNotice(managed?.drift);
  if (!notice) return null;
  return (
    <p role="status" className={cn("flex items-start gap-2 rounded-sm border border-accent-line bg-accent-soft px-3 py-2 text-13 text-fg", className)}>
      <FileCode2 aria-hidden="true" className="mt-0.5 size-3.5 shrink-0 text-accent" />
      <span>{notice}</span>
    </p>
  );
}

/** The one line in an edit form for something a file manages. */
export function ManagedEditNote({ managed, className }: { managed: Managed | null | undefined; className?: string }) {
  if (!managed) return null;
  const where = sourceLabel(managed.source);
  return (
    <p className={cn("flex items-start gap-1.5 text-xs text-muted", className)}>
      <Info aria-hidden="true" className="mt-0.5 size-3 shrink-0" />
      <span>
        Managed in code{where ? <> by <span className="font-mono">{where}</span></> : null}. You can still save here. {NEXT_APPLY}
      </span>
    </p>
  );
}

/**
 * The one line in a revoke or remove confirmation for something a file
 * manages: the file still lists it, so an apply brings it back (an agent
 * with new credentials). `what` is "agent" or "rule".
 */
export function ManagedRemoveNote({ managed, what, className }: { managed: Managed | null | undefined; what: string; className?: string }) {
  if (!managed) return null;
  const where = sourceLabel(managed.source);
  return (
    <p className={cn("flex items-start gap-1.5 text-xs text-muted", className)}>
      <Info aria-hidden="true" className="mt-0.5 size-3 shrink-0" />
      <span>
        A config file manages this {what}{where ? <> (<span className="font-mono">{where}</span>)</> : null}. {REMOVED_HERE}
      </span>
    </p>
  );
}

/**
 * "Stop managing in code?", confirmed. The action clears the marker
 * (DELETE …/managed); the resource keeps its settings. Opened from the
 * badge's popover, which is gone by the time the dialog closes, so focus goes
 * back to `returnFocus` (the badge) when it is still on the page.
 */
export function UnmanageDialog({
  open,
  onClose,
  subject,
  action,
  fields,
  returnFocus,
}: {
  open: boolean;
  onClose: () => void;
  /** "Triage bot", "the reset_password rule". */
  subject: string;
  action: FormAction;
  fields: Record<string, string>;
  returnFocus?: RefObject<HTMLElement | null>;
}) {
  const [state, formAction, pending] = useActionState<{ error: string | null }, FormData>(async (prev, form) => {
    const next = await action(prev, form);
    if (!next.error) onClose();
    return next;
  }, { error: null });
  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent
        onCloseAutoFocus={(e) => {
          const target = returnFocus?.current;
          if (target?.isConnected) {
            e.preventDefault();
            target.focus();
          }
        }}
      >
        <form action={formAction} className="grid gap-4">
          {Object.entries(fields).map(([name, value]) => (
            <input key={name} type="hidden" name={name} value={value} />
          ))}
          <DialogHeader>
            <DialogTitle>Stop managing {subject} in code?</DialogTitle>
            <DialogDescription>
              The dashboard owns it again and it keeps its settings as they are now. If the file still lists it, the next apply
              takes it over again, so remove it from the file too.
            </DialogDescription>
          </DialogHeader>
          <p role="alert" className="text-sm text-danger empty:hidden">
            {state.error}
          </p>
          <DialogFooter>
            <Button type="button" onClick={onClose} disabled={pending}>
              Cancel
            </Button>
            <Button type="submit" variant="primary" disabled={pending}>
              {pending ? "Stopping…" : "Stop managing in code"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
