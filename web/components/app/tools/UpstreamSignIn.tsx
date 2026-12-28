"use client";

import { KeyRound } from "lucide-react";
import { useActionState, useId, useState } from "react";

import { startUpstreamSignIn } from "@/app/app/upstream-actions";
import { Field } from "@/components/app/tools/ConnectionFields";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog";
import { Spinner } from "@/components/ui/spinner";
import { submitKeepingValues } from "@/lib/form-submit";

export function UpstreamSignIn({ id, reconnect }: { id: string; reconnect: boolean }) {
  return (
    <Dialog>
      <DialogTrigger asChild>
        <Button variant={reconnect ? "secondary" : "primary"}>
          <KeyRound aria-hidden="true" />
          {reconnect ? "Reconnect account" : "Connect account"}
        </Button>
      </DialogTrigger>
      <DialogContent className="max-h-[calc(100dvh-2rem)] grid-cols-[minmax(0,1fr)] overflow-y-auto">
        <SignInForm id={id} />
      </DialogContent>
    </Dialog>
  );
}

function SignInForm({ id }: { id: string }) {
  const [manual, setManual] = useState(false);
  const manualId = useId();
  const [state, action, pending] = useActionState(
    async (_previous: { error: string }, data: FormData) =>
      startUpstreamSignIn(id, String(data.get("client_id") ?? ""), String(data.get("client_secret") ?? "")),
    { error: "" },
  );

  return (
    <form onSubmit={submitKeepingValues(action)} className="grid gap-4">
      <DialogHeader>
        <DialogTitle>Connect an account</DialogTitle>
        <DialogDescription>
          The whole workspace shares the access you grant. Use a service account with just the permissions these tools need.
        </DialogDescription>
      </DialogHeader>
      <fieldset className="grid gap-3" disabled={pending}>
        <div className="flex items-center gap-2">
          <Checkbox id={manualId} checked={manual} onCheckedChange={(checked) => setManual(checked === true)} />
          <label htmlFor={manualId} className="cursor-pointer text-13 text-fg">Use a pre-registered OAuth client</label>
        </div>
        {manual ? (
          <>
            <Field label="Client ID" name="client_id" required maxLength={2048} />
            <Field
              label="Client secret (optional)"
              type="password"
              name="client_secret"
              maxLength={2048}
              hint="Enter a secret if the provider issued one."
            />
          </>
        ) : null}
      </fieldset>
      <p role="alert" className="text-13 text-fail empty:hidden">{state.error}</p>
      <DialogFooter>
        <Button type="submit" variant="primary" disabled={pending}>
          {pending ? <Spinner aria-hidden="true" /> : null}
          Continue to sign in
        </Button>
      </DialogFooter>
    </form>
  );
}
