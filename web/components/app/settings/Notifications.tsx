import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { Section } from "@/components/app/PageParts";
import { ConnectSlack, SlackConnectionNotice } from "@/components/app/settings/ConnectSlack";
import { AddChannel, ChannelControls } from "@/components/app/settings/NotificationForms";
import { Tag } from "@/components/app/StatusBadge";
import { type Channel, type Delivery, listChannels } from "@/lib/approvals";
import { NOTIFICATION_EVENT_LABELS } from "@/lib/approvals-format";
import { formatTimestamp } from "@/lib/format";
import { getCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

const KIND_LABEL: Record<Channel["kind"], string> = { slack: "Slack webhook", slack_app: "Slack app", webhook: "Webhook", email: "Email" };

function deliveryLine(d: Delivery | null): { text: string; tone: string } {
  if (!d) return { text: "Nothing sent yet", tone: "text-muted" };
  const when = formatTimestamp(d.delivered_at ?? d.failed_at ?? d.created_at);
  switch (d.state) {
    case "delivered":
      return { text: `Last sent ${when}`, tone: "text-muted" };
    case "failed":
      return { text: `Failed ${when}: ${d.last_error ?? `HTTP ${d.last_status}`}`, tone: "text-danger" };
    case "retrying":
      return {
        text: `Retrying (try ${d.attempts + 1} at ${formatTimestamp(d.next_attempt_at)}): ${d.last_error ?? `HTTP ${d.last_status}`}`,
        tone: "text-accent",
      };
    default:
      return { text: "Sending…", tone: "text-muted" };
  }
}

/**
 * Settings section: where held calls are announced, so nobody has to watch
 * the inbox. Every channel gets the events it subscribes to, with links back
 * to the call. Failed sends are retried for about six hours.
 */
export async function Notifications({
  approverEmails,
  slackStatus,
}: { approverEmails?: readonly string[]; slackStatus?: string } = {}) {
  const [result, user] = await Promise.all([listChannels(), getCurrentUser()]);
  // The people who can approve: the workspace's admins once the members list
  // is passed in (see merge notes), otherwise at least the person adding it.
  const recipients = approverEmails ?? (user?.email && !user.isDemo ? [user.email] : []);
  const reconnect = result.ok && result.data.channels.some((ch) => ch.reconnect);
  const hasSlackApp = result.ok && result.data.channels.some((ch) => ch.kind === "slack_app");
  const interactive = result.ok && Boolean(result.data.slack_enabled);
  return (
    <Section
      title="Notifications"
      description="Tell people when a call is held, decided, expired or withdrawn. Each message links straight to the call. A failed send is retried, waiting 30 seconds and doubling up to an hour."
    >
      <SlackConnectionNotice status={slackStatus} />
      {result.ok ? (
        <div className="flex flex-col gap-6">
          {result.data.channels.length === 0 ? (
            <p className="rounded-md border border-dashed border-line-strong p-4 text-sm text-muted">
              No channels yet. Held calls only show on the Approvals page.
            </p>
          ) : (
            <ul className="divide-y divide-line rounded-md border border-line" aria-label="Notification channels">
              {result.data.channels.map((ch) => {
                const last = deliveryLine(ch.last_delivery);
                const revoked = Boolean(ch.reconnect);
                return (
                  <li key={ch.id} className="flex flex-wrap items-start justify-between gap-3 px-4 py-3">
                    <div className="min-w-0">
                      <p className="flex flex-wrap items-center gap-2 text-sm text-fg">
                        {ch.name}
                        <Tag>{KIND_LABEL[ch.kind]}</Tag>
                        {ch.enabled ? null : <Tag className="text-muted">off</Tag>}
                      </p>
                      <p className="mt-0.5 truncate font-mono text-2xs text-muted">
                        {ch.kind === "email" ? ch.recipients.join(", ") : ch.target_hint}
                      </p>
                      <p className="mt-1 text-xs text-muted">{ch.events.map((e) => NOTIFICATION_EVENT_LABELS[e] ?? e).join(" · ")}</p>
                      <p className={cn("mt-1 text-xs", last.tone)}>{last.text}</p>
                      {revoked ? (
                        <div className="mt-3 flex flex-col gap-2">
                          <p className="text-xs text-fail">Slack access was revoked.</p>
                          {interactive ? (
                            <>
                              <p className="text-xs text-muted">Choose the same channel in Slack to restore approvals.</p>
                              <ConnectSlack mode="reconnect" />
                            </>
                          ) : null}
                        </div>
                      ) : null}
                    </div>
                    <ChannelControls id={ch.id} name={ch.name} enabled={ch.enabled} canTest={!revoked} />
                  </li>
                );
              })}
            </ul>
          )}
          {interactive && !reconnect ? <ConnectSlack mode={hasSlackApp ? "add" : "connect"} /> : null}
          <AddChannel
            events={result.data.events}
            sealing={result.data.sealing}
            defaultRecipients={recipients}
            oneWay={interactive}
          />
        </div>
      ) : (
        <ApiProblem status={result.status} error={result.error} next="/app/settings" />
      )}
    </Section>
  );
}
