import { OctagonX } from "lucide-react";

import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { PageHeader } from "@/components/app/PageParts";
import { SlackLinkConfirmation } from "@/components/app/SlackLinkConfirmation";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { apiGet } from "@/lib/api";

type SlackIdentity = { team: string; slack_user: string };
const linkUnavailable = "This link may have expired or belong to a different workspace. Switch to the workspace for this call, or click the decision in Slack for a fresh link.";

export async function SlackLinkPage({ user, code }: { user: WorkspaceUser; code: string }) {
  const result = code ? await apiGet<SlackIdentity>(`/v1/slack/link/${encodeURIComponent(code)}`) : null;

  return (
    <>
      <PageHeader eyebrow={user.workspaceName} title="Link your Slack account" />
      <div className="border-t border-line pt-6">
        {result?.ok ? (
          <div className="flex max-w-lg flex-col gap-5">
            <p className="text-sm text-muted">
              Check both identities before you link them. Workspace admins can approve or reject held calls from Slack.
            </p>
            <dl className="grid gap-4 rounded-md border border-line p-4 sm:grid-cols-2">
              <div className="min-w-0">
                <dt className="text-xs text-muted">Conduit</dt>
                <dd className="mt-1 text-sm wrap-anywhere text-fg">{user.name || user.email || user.id}</dd>
                {user.email && user.name ? <dd className="text-xs wrap-anywhere text-muted">{user.email}</dd> : null}
              </div>
              <div className="min-w-0">
                <dt className="text-xs text-muted">Slack workspace</dt>
                <dd className="mt-1 text-sm wrap-anywhere text-fg">{result.data.team}</dd>
                <dt className="mt-3 text-xs text-muted">Slack user ID</dt>
                <dd className="mt-1 font-mono text-xs wrap-anywhere text-fg">{result.data.slack_user}</dd>
              </div>
            </dl>
            <SlackLinkConfirmation code={code} />
          </div>
        ) : result && ![400, 403, 404, 409].includes(result.status ?? 0) ? (
          <ApiProblem status={result.status} error={result.error} next={`/app/slack/link?code=${encodeURIComponent(code)}`} />
        ) : (
          <div role="alert" className="flex max-w-lg gap-3 rounded-md border border-fail/30 bg-fail-soft p-3 text-sm">
            <OctagonX aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-fail" />
            <div>
              <h2 className="font-medium text-fg">{result?.status === 403 ? "Workspace membership required" : "Slack link unavailable"}</h2>
              <p className="mt-1 text-muted">
                {result?.status === 403 ? "Switch to the workspace for this call, then open the link again." : linkUnavailable}
              </p>
            </div>
          </div>
        )}
      </div>
    </>
  );
}
