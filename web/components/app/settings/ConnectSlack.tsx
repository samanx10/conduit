"use client";

import { OctagonX } from "lucide-react";
import { useActionState, useEffect, useRef } from "react";

import { connectSlack } from "@/app/app/slack-actions";
import { DemoLock } from "@/components/app/DemoLock";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/spinner";

const SLACK_ACTION = {
  connect: "Connect Slack",
  reconnect: "Reconnect Slack",
  add: "Add Slack approval channel",
} as const;

export function ConnectSlack({ mode }: { mode: keyof typeof SLACK_ACTION }) {
  const [state, action, pending] = useActionState(connectSlack, { error: "" });

  return (
    <div className="flex min-w-0 flex-col items-start gap-2">
      <DemoLock min="admin">
        <form action={action} className="flex min-w-0 flex-col items-start gap-2">
          <Button type="submit" variant={mode === "add" ? "secondary" : "primary"} size={mode === "reconnect" ? "sm" : "md"} disabled={pending}>
            {pending ? <Spinner aria-hidden="true" /> : null}
            {SLACK_ACTION[mode]}
          </Button>
          <p role="alert" className="text-13 wrap-anywhere text-fail empty:hidden">{state.error}</p>
        </form>
      </DemoLock>
      {mode === "reconnect" ? null : (
        <p className="text-xs text-muted">Pick a channel where admins can approve or reject held calls.</p>
      )}
    </div>
  );
}

const SLACK_STATUS: Record<string, { title: string; body?: string; error?: boolean }> = {
  connected: { title: "Slack connected. Send a test message to verify the channel." },
  cancelled: { title: "Slack sign-in was cancelled." },
  expired: { title: "Slack sign-in expired", body: "Start a new connection from Notifications.", error: true },
  failed: {
    title: "Slack could not connect",
    body: "Try connecting again. Check that you can install the app in that Slack workspace.",
    error: true,
  },
};

export function SlackConnectionNotice({ status }: { status?: string }) {
  const result = useRef<HTMLDivElement>(null);
  const notice = status && Object.hasOwn(SLACK_STATUS, status) ? SLACK_STATUS[status] : null;

  useEffect(() => {
    if (result.current && window.location.hash === "#notifications") {
      result.current.scrollIntoView({ block: "start", behavior: "instant" });
      result.current.focus({ preventScroll: true });
    }
  }, [notice]);

  if (!notice) return <div id="notifications" />;
  return (
    <div id="notifications" ref={result} tabIndex={-1} role={notice.error ? "alert" : "status"} className="mb-4">
      {notice.error ? (
        <div className="flex gap-3 rounded-md border border-fail/30 bg-fail-soft p-3 text-sm">
          <OctagonX aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-fail" />
          <div>
            <h3 className="font-medium text-fg">{notice.title}</h3>
            <p className="mt-1 text-muted">{notice.body}</p>
          </div>
        </div>
      ) : <p className="text-sm text-fg">{notice.title}</p>}
    </div>
  );
}
