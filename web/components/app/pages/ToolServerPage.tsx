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

export async function ToolServerPage({ user, id }: { user: WorkspaceUser; id: string }) {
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
  return (
    <>
      <div className="mb-4">{back}</div>
      <PageHeader
        eyebrow={user.workspaceName}
        title={<span className="wrap-anywhere">{upstream.name}</span>}
        description={
          <span className="flex flex-col gap-1.5">
            <span className="font-mono text-xs break-all">{upstream.url || upstream.host}</span>
            <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <StatusDot dot={status.dot} label={status.label} />
              {upstream.last_synced_at ? <span className="text-xs">Synced {formatTimestamp(upstream.last_synced_at)}</span> : null}
            </span>
          </span>
        }
      />
      <div className="flex flex-col gap-6 border-t border-line pt-6">
        <ServerActions server={upstream} />
        {upstream.enabled && upstream.last_error ? (
          <div role="alert" className="rounded-md border border-line p-4 text-sm">
            <p className="font-mono text-xs wrap-anywhere text-fail">{upstream.last_error}</p>
            {fix ? <p className="mt-2 text-fg">{fix}</p> : null}
            {tools.length ? <p className="mt-2 text-13 text-muted">The list below is from the last sync that worked.</p> : null}
          </div>
        ) : null}
        {!upstream.enabled ? <p className="text-13 text-muted">Switched off: agents can&apos;t see or call these tools.</p> : null}
        {tools.length ? (
          <ToolReview serverId={upstream.id} syncedAt={upstream.last_synced_at} tools={tools} />
        ) : (
          <EmptyState
            icon={<Wrench />}
            title="No tools"
            description={upstream.status === "ok" ? "The server offers no tools. Sync again after it adds some." : "Its tools appear after a sync that works."}
          />
        )}
      </div>
    </>
  );
}
