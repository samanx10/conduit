import { OctagonX, Wrench } from "lucide-react";
import Link from "next/link";
import { Suspense } from "react";

import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { EmptyState, PageHeader } from "@/components/app/PageParts";
import { StatusDot, Tag } from "@/components/app/StatusBadge";
import { AddServerButton } from "@/components/app/tools/AddServerDialog";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { Skeleton } from "@/components/ui/skeleton";
import { formatTimestamp, plural } from "@/lib/format";
import { listUpstreams } from "@/lib/governance";
import { serverStatus } from "@/lib/upstreams";

const OAUTH_STATUS: Record<string, { title: string; body: string; error?: boolean }> = {
  cancelled: { title: "Account sign-in cancelled", body: "Open the server to start sign-in again." },
  expired: { title: "Sign-in session expired", body: "Open the server to connect or reconnect your account.", error: true },
  failed: { title: "Could not connect the account", body: "Open the server and check its sign-in settings.", error: true },
};

export function ToolsPage({ user, oauthStatus }: { user: WorkspaceUser; oauthStatus?: string }) {
  const notice = oauthStatus && Object.hasOwn(OAUTH_STATUS, oauthStatus) ? OAUTH_STATUS[oauthStatus] : null;
  return (
    <>
      <PageHeader
        eyebrow={user.workspaceName}
        title="Tools"
        description="Connect your own MCP servers. Their tools get the same grants, approval rules and audit log as the built-in ones."
        actions={<AddServerButton />}
      />
      {notice ? (
        <div
          role={notice.error ? "alert" : "status"}
          className={notice.error ? "mb-4 flex gap-3 rounded-md border border-fail/30 bg-fail-soft p-3 text-sm" : "mb-4 text-sm"}
        >
          {notice.error ? <OctagonX aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-fail" /> : null}
          <div>
            <h2 className="font-medium text-fg">{notice.title}</h2>
            <p className="mt-1 text-muted">{notice.body}</p>
          </div>
        </div>
      ) : null}
      <Suspense fallback={<Skeleton className="h-48 w-full" />}>
        <ServerList />
      </Suspense>
    </>
  );
}

export function ServersOff() {
  return (
    <EmptyState
      icon={<Wrench />}
      title="MCP servers are switched off"
      description={
        <>
          This gateway has them turned off. Whoever runs it can set <code className="font-mono">UPSTREAMS_ENABLED=1</code> and restart it.
        </>
      }
    />
  );
}

async function ServerList() {
  const result = await listUpstreams();
  if (!result.ok) {
    if (result.code === "UPSTREAMS_DISABLED") return <ServersOff />;
    return <ApiProblem status={result.status} error={result.error} next="/app/tools" />;
  }
  const { upstreams } = result.data;
  if (upstreams.length === 0) {
    return (
      <EmptyState
        icon={<Wrench />}
        title="No servers yet"
        description="Add the URL of an MCP server. Its tools wait for approval until you review them."
        action={<AddServerButton hint={false} />}
      />
    );
  }
  return (
    <ul className="@container divide-y divide-line border-y border-line">
      {upstreams.map((u) => {
        const status = serverStatus(u);
        return (
          <li key={u.id}>
            <Link
              href={`/app/tools/${u.id}`}
              className="grid gap-x-6 gap-y-2 py-4 hover:bg-raised focus-visible:outline-2 focus-visible:outline-accent @2xl:grid-cols-[minmax(0,1fr)_10rem_12rem] @2xl:items-center @2xl:px-2"
            >
              <span className="min-w-0">
                <span className="flex flex-wrap items-center gap-2">
                  <span className="text-sm font-medium wrap-anywhere text-fg">{u.name}</span>
                  {u.tools_need_review ? (
                    <Tag className="border-accent-line text-accent">{u.tools_need_review} to review</Tag>
                  ) : null}
                  {u.managed ? <Tag>managed in code</Tag> : null}
                </span>
                <span className="mt-1 block font-mono text-xs wrap-anywhere text-muted">
                  {u.slug} · {u.transport === "runner" ? "Local runner" : u.host}
                </span>
              </span>
              <span className="flex flex-col gap-1">
                <StatusDot dot={status.dot} label={status.label} />
                <span className="text-xs text-muted tabular-nums">{plural(u.tools, "tool")}</span>
              </span>
              <span className="text-xs text-muted tabular-nums">
                {u.last_synced_at ? `Synced ${formatTimestamp(u.last_synced_at)}` : "Not synced yet"}
              </span>
            </Link>
          </li>
        );
      })}
    </ul>
  );
}
