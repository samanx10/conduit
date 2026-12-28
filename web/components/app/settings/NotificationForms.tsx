"use client";

import { Check, Copy } from "lucide-react";
import { useActionState, useRef, useState } from "react";
import { toast } from "sonner";

import {
  type ChannelState,
  createChannel,
  deleteChannel,
  setChannelEnabled,
  type TestState,
  testChannel,
} from "@/app/app/approval-actions";
import { DemoLock } from "@/components/app/DemoLock";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import type { ActionState } from "@/lib/action-state";
import { NOTIFICATION_EVENT_LABELS } from "@/lib/approvals-format";
import { submitKeepingValues } from "@/lib/form-submit";
import { cn } from "@/lib/utils";

const KINDS = [
  { kind: "slack", label: "Slack webhook", help: "An incoming webhook URL from your Slack app (https://hooks.slack.com/…)." },
  { kind: "webhook", label: "Webhook", help: "Your own HTTPS endpoint. Each request is signed with a secret shown once." },
  { kind: "email", label: "Email", help: "Up to 20 addresses." },
] as const;

const initial: ChannelState = { error: null, secret: null, name: null };

/**
 * Add a channel. A webhook's signing secret is shown here once, right after it
 * is created. An email channel starts with the workspace's approvers filled in.
 */
export function AddChannel({
  events,
  sealing,
  defaultRecipients = [],
  oneWay = false,
}: {
  events: string[];
  sealing: boolean;
  defaultRecipients?: readonly string[];
  oneWay?: boolean;
}) {
  const [kind, setKind] = useState<(typeof KINDS)[number]["kind"]>("slack");
  const form = useRef<HTMLFormElement>(null);
  const [state, action, pending] = useActionState(async (prev: ChannelState, data: FormData) => {
    const next = await createChannel(prev, data);
    if (!next.error) {
      toast.success(`Added ${next.name}. Use Send test to check it.`);
      form.current?.reset();
      // reset() puts the radios back on Slack; the fields follow the same kind.
      setKind("slack");
    }
    return next;
  }, initial);
  const needsUrl = kind !== "email";

  return (
    <DemoLock min="admin">
      <div className="flex flex-col gap-4">
        {state.secret ? <SigningSecret secret={state.secret} name={state.name ?? "the webhook"} /> : null}
        <form ref={form} onSubmit={submitKeepingValues(action)} className="flex flex-col gap-4 rounded-md border border-line p-4" aria-label="Add a notification channel">
          {oneWay ? <h3 className="text-sm font-medium text-fg">One-way notifications</h3> : null}
          <fieldset className="flex flex-wrap gap-4">
            <legend className="mb-2 text-xs text-muted">Send to</legend>
            {KINDS.map((k) => (
              <label key={k.kind} className="flex items-center gap-2 text-sm text-fg">
                <input
                  type="radio"
                  name="kind"
                  value={k.kind}
                  checked={kind === k.kind}
                  onChange={() => setKind(k.kind)}
                  className="accent-[var(--color-fg)]"
                />
                {k.label}
              </label>
            ))}
          </fieldset>
          <p className="-mt-2 text-xs text-muted">{KINDS.find((k) => k.kind === kind)?.help}</p>
          {needsUrl && !sealing ? (
            <p role="note" className="text-xs text-accent">
              This gateway has no CONDUIT_SECRETS_KEY, so it can&apos;t store a URL encrypted. Email channels still work.
            </p>
          ) : null}
          <div className="flex flex-wrap gap-3">
            <label className="flex flex-col gap-1 text-xs text-muted">
              Name
              <Input name="name" required maxLength={80} placeholder={kind === "email" ? "Security team" : "#approvals"} className="w-52" />
            </label>
            {needsUrl ? (
              <label className="flex min-w-64 flex-1 flex-col gap-1 text-xs text-muted">
                URL (kept encrypted, never shown again)
                <Input
                  name="url"
                  type="url"
                  required
                  autoComplete="off"
                  placeholder={kind === "slack" ? "https://hooks.slack.com/services/…" : "https://example.com/conduit-hook"}
                  className="font-mono text-xs"
                />
              </label>
            ) : (
              <label className="flex min-w-64 flex-1 flex-col gap-1 text-xs text-muted">
                Email addresses (one per line or comma separated)
                <Textarea
                  name="recipients"
                  required
                  rows={2}
                  defaultValue={defaultRecipients.join("\n")}
                  placeholder="priya@acme.example"
                  className="text-sm"
                />
              </label>
            )}
          </div>
          <fieldset className="flex flex-col gap-2">
            <legend className="mb-1 text-xs text-muted">Notify when</legend>
            {events.map((e) => (
              <label key={e} className="flex items-center gap-2 text-sm text-fg">
                <Checkbox name="events" value={e} defaultChecked={e !== "call.withdrawn"} />
                {NOTIFICATION_EVENT_LABELS[e] ?? e}
              </label>
            ))}
          </fieldset>
          <div className="flex flex-wrap items-center gap-3">
            <Button type="submit" variant={oneWay ? "secondary" : "primary"} disabled={pending || (needsUrl && !sealing)}>
              {pending ? "Adding…" : "Add channel"}
            </Button>
            {state.error ? (
              <p role="alert" className="text-sm text-danger">
                {state.error}
              </p>
            ) : null}
          </div>
        </form>
      </div>
    </DemoLock>
  );
}

function SigningSecret({ secret, name }: { secret: string; name: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <div role="status" className="rounded-md border border-accent-line bg-accent-soft p-4">
      <p className="text-sm text-fg">Signing secret for {name}. Copy it now: it is not shown again.</p>
      <p className="mt-1 text-xs text-muted">
        Each request carries X-Conduit-Signature: t=&lt;unix time&gt;,v1=&lt;hex HMAC-SHA256 of &quot;t.body&quot;&gt;. Check it, and
        refuse a timestamp older than five minutes.
      </p>
      <div className="mt-3 flex items-center gap-2">
        <code className="min-w-0 flex-1 truncate rounded-sm bg-surface px-2 py-1.5 font-mono text-xs text-fg">{secret}</code>
        <Button
          type="button"
          size="sm"
          onClick={async () => {
            await navigator.clipboard.writeText(secret);
            setCopied(true);
          }}
        >
          {copied ? <Check /> : <Copy />}
          {copied ? "Copied" : "Copy"}
        </Button>
      </div>
    </div>
  );
}

/** One channel's controls: send a test, turn it on or off, remove it. */
export function ChannelControls({
  id,
  name,
  enabled,
  canTest = true,
}: {
  id: string;
  name: string;
  enabled: boolean;
  canTest?: boolean;
}) {
  const [test, testAction, testing] = useActionState(testChannel, { error: null, outcome: null } as TestState);
  const [toggle, toggleAction, toggling] = useActionState(setChannelEnabled, { error: null } as ActionState);
  const [confirming, setConfirming] = useState(false);
  const [removed, removeAction, removing] = useActionState(deleteChannel, { error: null } as ActionState);
  const error = test.error ?? toggle.error ?? removed.error;

  return (
    <DemoLock min="admin" hint={false}>
      <div className="flex flex-col items-end gap-1">
        <div className="flex flex-wrap items-center justify-end gap-1">
          {canTest ? (
            <form action={testAction}>
              <input type="hidden" name="channel_id" value={id} />
              <Button type="submit" size="sm" disabled={testing || !enabled}>
                {testing ? "Sending…" : "Send test"}
              </Button>
            </form>
          ) : null}
          <form action={toggleAction}>
            <input type="hidden" name="channel_id" value={id} />
            <input type="hidden" name="enabled" value={enabled ? "false" : "true"} />
            <Button type="submit" size="sm" variant="ghost" disabled={toggling}>
              {enabled ? "Turn off" : "Turn on"}
            </Button>
          </form>
          {confirming ? (
            <form action={removeAction} className="flex items-center gap-1">
              <input type="hidden" name="channel_id" value={id} />
              <Button type="submit" size="sm" variant="danger" disabled={removing}>
                {removing ? "Removing…" : `Remove ${name}`}
              </Button>
              <Button type="button" size="sm" variant="ghost" onClick={() => setConfirming(false)}>
                Keep
              </Button>
            </form>
          ) : (
            <Button type="button" size="sm" variant="ghost" onClick={() => setConfirming(true)}>
              Remove
            </Button>
          )}
        </div>
        <p role="status" className={cn("text-xs empty:hidden", error ? "text-danger" : "text-muted")}>
          {error ?? test.outcome}
        </p>
      </div>
    </DemoLock>
  );
}
