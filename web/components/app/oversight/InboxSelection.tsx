"use client";

import { createContext, type ReactNode, use, useActionState, useMemo, useState } from "react";
import { toast } from "sonner";

import { type BulkState, rejectSelected } from "@/app/app/approval-actions";
import { announceApprovalsChanged } from "@/components/app/oversight/pending-store";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";

type Selection = {
  selected: ReadonlySet<string>;
  toggle: (id: string, on?: boolean) => void;
  setAll: (on: boolean) => void;
  ids: readonly string[];
};

const SelectionContext = createContext<Selection | null>(null);

function useSelection(): Selection {
  const s = use(SelectionContext);
  if (!s) throw new Error("useSelection needs <InboxSelection>");
  return s;
}

/**
 * Multi-select over the inbox's cards, for "Reject selected" (an injection
 * flood is many calls at once). Selection lives only in this page view.
 */
export function InboxSelection({ ids, canDecide, children }: { ids: string[]; canDecide: boolean; children: ReactNode }) {
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const visible = useMemo(() => new Set(ids), [ids]);
  // Drop selections whose cards left the list (decided, expired, refreshed).
  const live = useMemo(() => new Set([...selected].filter((id) => visible.has(id))), [selected, visible]);
  const value = useMemo<Selection>(
    () => ({
      selected: live,
      ids,
      toggle: (id, on) =>
        setSelected((prev) => {
          const next = new Set(prev);
          if (on ?? !next.has(id)) next.add(id);
          else next.delete(id);
          return next;
        }),
      setAll: (on) => setSelected(on ? new Set(ids) : new Set()),
    }),
    [live, ids],
  );
  return (
    <SelectionContext value={value}>
      {canDecide && ids.length > 1 ? <BulkBar /> : null}
      {children}
    </SelectionContext>
  );
}

/** The checkbox on one card. `x` toggles it from the keyboard. */
export function SelectCall({ id, label }: { id: string; label: string }) {
  const { selected, toggle } = useSelection();
  return (
    <Checkbox
      data-action="select"
      checked={selected.has(id)}
      onCheckedChange={(on) => toggle(id, on === true)}
      aria-label={`Select ${label}`}
    />
  );
}

const initial: BulkState = { error: null, rejected: null, skipped: [] };

function BulkBar() {
  const { selected, setAll, ids } = useSelection();
  const [confirming, setConfirming] = useState(false);
  const [state, action, pending] = useActionState(async (prev: BulkState, form: FormData) => {
    const next = await rejectSelected(prev, form);
    if (next.rejected !== null) {
      announceApprovalsChanged();
      toast.success(`Rejected ${next.rejected} ${next.rejected === 1 ? "call" : "calls"}. None of them will run.`, {
        description: next.skipped.length ? `Skipped: ${next.skipped.join("; ")}` : undefined,
      });
      setAll(false);
      setConfirming(false);
    }
    return next;
  }, initial);

  const n = selected.size;
  const all = n > 0 && n === ids.length;
  return (
    <form
      action={action}
      aria-label="Selected calls"
      className="flex flex-wrap items-center gap-3 rounded-md border border-line bg-sunken px-3 py-2"
    >
      <label className="flex items-center gap-2 text-sm text-fg">
        <Checkbox
          checked={all ? true : n > 0 ? "indeterminate" : false}
          onCheckedChange={(on) => setAll(on === true)}
          aria-label="Select every call on this page"
        />
        {n > 0 ? `${n} selected` : "Select calls to reject them together"}
      </label>
      {[...selected].map((id) => (
        <input key={id} type="hidden" name="call_id" value={id} />
      ))}
      {n > 0 && !confirming ? (
        <Button type="button" variant="danger" size="sm" onClick={() => setConfirming(true)}>
          Reject selected
        </Button>
      ) : null}
      {n > 0 && confirming ? (
        <>
          <label className="flex min-w-56 flex-1 flex-col gap-1 text-xs text-muted">
            Reason (optional; each agent can read it)
            <Input name="reason" maxLength={500} placeholder="Injected prompt; not requested" autoFocus />
          </label>
          <Button type="submit" variant="danger" size="sm" disabled={pending}>
            {pending ? "Rejecting…" : `Confirm: reject ${n}`}
          </Button>
          <Button type="button" size="sm" disabled={pending} onClick={() => setConfirming(false)}>
            Go back
          </Button>
        </>
      ) : null}
      {state.error ? (
        <p role="alert" className="w-full text-sm text-danger">
          {state.error}
        </p>
      ) : null}
    </form>
  );
}
