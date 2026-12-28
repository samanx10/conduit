"use client";

import { useActionState } from "react";

import { linkSlack } from "@/app/app/slack-actions";
import { DemoLock } from "@/components/app/DemoLock";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/spinner";

export function SlackLinkConfirmation({ code }: { code: string }) {
  const [state, action, pending] = useActionState(
    async (): Promise<{ linked: boolean; error: string | null }> => {
      const result = await linkSlack(code);
      return { linked: result.error === null, error: result.error };
    },
    { linked: false, error: null },
  );

  if (state.linked) {
    return <p role="status" className="text-sm text-fg">Account linked. Go back to Slack and click the decision again.</p>;
  }
  return (
    <DemoLock min="member">
      <form action={action} className="flex flex-col items-start gap-2">
        <Button type="submit" variant="primary" disabled={pending}>
          {pending ? <Spinner aria-hidden="true" /> : null}
          Link Slack account
        </Button>
        <p role="alert" className="text-13 text-fail empty:hidden">{state.error}</p>
      </form>
    </DemoLock>
  );
}
