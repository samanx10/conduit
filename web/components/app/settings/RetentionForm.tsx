"use client";

import { useActionState, useState } from "react";
import { toast } from "sonner";

import { saveRetention } from "@/app/app/audit/actions";
import { DemoLock } from "@/components/app/DemoLock";
import { Button } from "@/components/ui/button";
import { fieldStyles, Input } from "@/components/ui/input";
import type { ActionState } from "@/lib/action-state";
import { RETENTION_CHOICES, RETENTION_MAX, RETENTION_MIN, retentionLabel } from "@/lib/audit-format";
import { cn } from "@/lib/utils";
import { submitKeepingValues } from "@/lib/form-submit";

export function RetentionForm({ days }: { days: number | null }) {
  const preset = days === null ? "forever" : (RETENTION_CHOICES as readonly number[]).includes(days) ? String(days) : "custom";
  const [choice, setChoice] = useState(preset);
  const [state, action, pending] = useActionState(async (prev: ActionState, form: FormData) => {
    const next = await saveRetention(prev, form);
    if (!next.error) toast.success("Retention saved. The next scheduled prune applies it.");
    return next;
  }, { error: null });

  return (
    <DemoLock min="owner">
      <form onSubmit={submitKeepingValues(action)} className="flex flex-wrap items-end gap-3">
        <label className="flex flex-col gap-1 text-xs text-muted">
          Keep audit rows for
          <select
            name={choice === "custom" ? undefined : "retention_days"}
            value={choice}
            onChange={(e) => setChoice(e.target.value)}
            className={cn(fieldStyles, "h-8 w-44 pr-6")}
          >
            <option value="forever">Forever</option>
            {RETENTION_CHOICES.map((d) => (
              <option key={d} value={String(d)}>
                {retentionLabel(d)}
              </option>
            ))}
            <option value="custom">A number of days</option>
          </select>
        </label>
        {choice === "custom" ? (
          <label className="flex flex-col gap-1 text-xs text-muted">
            Days ({RETENTION_MIN} to {RETENTION_MAX})
            <Input
              name="retention_days"
              type="number"
              min={RETENTION_MIN}
              max={RETENTION_MAX}
              required
              defaultValue={days ?? undefined}
              className="w-32"
            />
          </label>
        ) : null}
        <Button type="submit" disabled={pending}>
          {pending ? "Saving…" : "Save"}
        </Button>
        {state.error ? (
          <p role="alert" className="w-full text-sm text-danger">
            {state.error}
          </p>
        ) : null}
      </form>
    </DemoLock>
  );
}
