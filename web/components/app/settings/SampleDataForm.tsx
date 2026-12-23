"use client";

import { useActionState } from "react";

import { setSampleDirectory } from "@/app/app/governance-actions";
import { DemoLock } from "@/components/app/DemoLock";
import { Button } from "@/components/ui/button";
import type { ActionState } from "@/lib/action-state";
import { plural } from "@/lib/format";

export function SampleDataForm({ people, accounts }: { people: number; accounts: number }) {
  const [state, formAction, pending] = useActionState<ActionState, FormData>(setSampleDirectory, { error: null });
  const present = people > 0 || accounts > 0;
  return (
    <div className="grid gap-4">
      <p className="text-sm text-fg">
        {present
          ? `${plural(people, "sample person", "sample people")} and ${plural(accounts, "sample account")} in this workspace.`
          : "No sample data in this workspace."}
      </p>
      <p className="max-w-xl text-13 text-muted">
        lookup_user and reset_password work on a directory of people. The sample is a fictional company (Acme) so you can try them
        before connecting your own directory. Sample rows are labelled in results, and removing them leaves every other row alone.
      </p>
      <DemoLock min="admin">
        <form action={formAction} className="flex flex-wrap items-center gap-3">
          <input type="hidden" name="op" value={present ? "remove" : "add"} />
          <Button type="submit" variant={present ? "danger" : "secondary"} disabled={pending}>
            {pending ? (present ? "Removing…" : "Adding…") : present ? "Remove sample data" : "Add sample data"}
          </Button>
          <p role="alert" className="text-xs text-danger empty:hidden">
            {state.error}
          </p>
        </form>
      </DemoLock>
    </div>
  );
}
