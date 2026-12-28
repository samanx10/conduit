import { ArrowLeft, Wrench } from "lucide-react";
import Link from "next/link";

import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { EmptyState, PageHeader } from "@/components/app/PageParts";
import { StatusDot } from "@/components/app/StatusBadge";
import { ServersOff } from "@/components/app/pages/ToolsPage";
import { ServerActions } from "@/components/app/tools/ServerActions";
import { ToolReview } from "@/components/app/tools/ToolReview";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { formatTimestamp } from "@/lib/format";
import { getUpstream } from "@/lib/governance";
import { serverStatus, statusFix } from "@/lib/upstreams";

const back = (
  <Link href="/app/tools" className="inline-flex w-fit items-center gap-1 text-13 text-muted hover:text-fg">
    <ArrowLeft aria-hidden="true" className="size-3.5" />
    All servers
  </Link>
);

export async function ToolServerPage({ user, id, signedIn }: { user: WorkspaceUser; id: string; signedIn?: boolean }) {
  const result = await getUpstream(id);
  if (!result.ok) {
    return (
      <div className="flex flex-col gap-4">
        {back}
        {result.code === "UPSTREAMS_DISABLED" ? (
          <ServersOff />
        ) : (
          <ApiProblem status={result.status} error={result.error} next={`/app/tools/${encodeURIComponent(id)}`} />
        )}
      </div>
    );
  }
  const { upstream, tools } = result.data;
  const status = serverStatus(upstream);
  const fix = statusFix(upstream);
  const oauthPending = upstream.auth_kind === "oauth" && !upstream.has_credential;
  const local = upstream.transport === "runner";
  return (
    <>
      <div className="mb-4">{back}</div>
      <PageHeader
        eyebrow={user.workspaceName}
        title={<span className="wrap-anywhere">{upstream.name}</span>}
        description={
          <span className="flex flex-col gap-1.5">
            <span className="font-mono text-xs break-all">{local ? "Local runner" : upstream.url || upstream.host}</span>
            <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <StatusDot dot={status.dot} label={status.label} />
              {upstream.last_synced_at ? <span className="text-xs">Synced {formatTimestamp(upstream.last_synced_at)}</span> : null}
            </span>
            {local && upstream.enabled && fix ? <span className="mt-1 text-13 text-muted">{fix}</span> : null}
          </span>
        }
      />
      <div className="flex flex-col gap-6 border-t border-line pt-6">
        {signedIn && upstream.has_credential ? <p role="status" className="text-sm text-fg">Account connected.</p> : null}
        <ServerActions server={upstream} />
        {upstream.enabled && upstream.last_error ? (
          <div role="alert" className="rounded-md border border-line p-4 text-sm">
            <p className="font-mono text-xs wrap-anywhere text-fail">{upstream.last_error}</p>
            {fix && !local ? <p className="mt-2 text-fg">{fix}</p> : null}
            {tools.length ? <p className="mt-2 text-13 text-muted">The list below is from the last sync that worked.</p> : null}
          </div>
        ) : null}
        {!local && upstream.enabled && fix && !upstream.last_error ? <p className="text-13 text-muted">{fix}</p> : null}
        {!upstream.enabled ? <p className="text-13 text-muted">Switched off: agents can&apos;t see or call these tools.</p> : null}
        {tools.length ? (
          <ToolReview serverId={upstream.id} syncedAt={upstream.last_synced_at} tools={tools} />
        ) : (
          <EmptyState
            icon={<Wrench />}
            title={oauthPending ? "Connect an account to load tools" : "No tools"}
            description={
              local
                ? "Tools appear when the local runner reports them."
                : oauthPending
                  ? upstream.enabled
                    ? "Conduit reads the server's tools after sign-in."
                    : "Switch the server on to connect an account."
                  : upstream.status === "ok"
                    ? "The server offers no tools. Sync again after it adds some."
                    : "Its tools appear after a successful sync."
            }
          />
        )}
      </div>
    </>
  );
}
