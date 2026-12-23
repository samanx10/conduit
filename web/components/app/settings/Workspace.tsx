import { DemoLock } from "@/components/app/DemoLock";
import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { Section } from "@/components/app/PageParts";
import { CopyId, DeleteWorkspace, RenameWorkspace, SelfApprovalToggle } from "@/components/app/settings/WorkspaceControls";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { getUsage, getWorkspaceSettings } from "@/lib/workspace";
import { type Capped, formatBytes, usageLine, usageRatio } from "@/lib/workspace-format";
import { roleAtLeast } from "@/lib/workspace-role";
import { cn } from "@/lib/utils";

/**
 * Settings → Workspace (Phase 8 W1 item 6): name (admins rename inline), the
 * id, what it uses against its caps, the self-approval setting, and the
 * owner's Delete workspace.
 */
export async function WorkspaceSection({ user }: { user: WorkspaceUser }) {
  const name = user.workspaceName ?? user.workspaceId;
  const [usage, settings] = await Promise.all([getUsage(), getWorkspaceSettings()]);
  const isAdmin = roleAtLeast(user.workspaceRole, "admin");
  return (
    <>
      <Section title="Workspace" description="Everything here (documents, agents, approvals, audit) belongs to this workspace only.">
        <dl className="grid grid-cols-[8rem_minmax(0,1fr)] items-center gap-y-3 text-sm">
          <dt className="text-muted">Name</dt>
          <dd>
            <RenameWorkspace name={name} canEdit={isAdmin && !user.isDemo} />
          </dd>
          <dt className="text-muted">Workspace id</dt>
          <dd>
            <CopyId id={user.workspaceId} />
          </dd>
        </dl>
      </Section>

      <Section title="Usage" description="Limits are set by whoever runs this gateway. Uploads past a limit are refused with the reason.">
        {usage.ok ? (
          <div className="grid gap-5 sm:grid-cols-2">
            <Meter label="Documents" value={usage.data.documents} unit="count" />
            <Meter label="Storage" value={usage.data.bytes} unit="bytes" />
            <Meter label="Active agents" value={usage.data.agents} unit="count" />
            <div className="flex flex-col gap-1">
              <span className="text-xs text-muted">Uploads in the last hour</span>
              <span className="font-mono text-sm text-fg">{usage.data.uploads_last_hour}</span>
              <span className="text-xs text-muted">
                {usage.data.upload_rate_per_hour ? `Each person can upload ${usage.data.upload_rate_per_hour} files an hour` : "No hourly limit"}
                {usage.data.max_upload_bytes ? `, up to ${formatBytes(usage.data.max_upload_bytes)} each.` : "."}
              </span>
            </div>
          </div>
        ) : (
          <ApiProblem status={usage.status} error={usage.error} code={usage.code} requestId={usage.requestId} next="/app/settings" />
        )}
      </Section>

      {!user.isDemo ? (
        <Section title="Approvals" description="Who may approve a held call.">
          {settings.ok ? (
            <DemoLock min="admin">
              <SelfApprovalToggle allowed={settings.data.settings.allow_self_approval} />
            </DemoLock>
          ) : (
            <ApiProblem status={settings.status} error={settings.error} code={settings.code} requestId={settings.requestId} next="/app/settings" />
          )}
        </Section>
      ) : null}

    </>
  );
}

/** The owner's Delete workspace, last on the page. */
export function DeleteWorkspaceSection({ user }: { user: WorkspaceUser }) {
  if (user.isDemo || user.workspaceRole !== "owner") return null;
  return (
    <Section title="Delete workspace" description="For when you're done with it. Only the owner sees this.">
      <DeleteWorkspace name={user.workspaceName ?? user.workspaceId} />
    </Section>
  );
}

function Meter({ label, value, unit }: { label: string; value: Capped; unit: "count" | "bytes" }) {
  const ratio = usageRatio(value);
  return (
    <div className="flex flex-col gap-1.5">
      <span className="text-xs text-muted">{label}</span>
      <span className="font-mono text-sm text-fg">{usageLine(value, unit)}</span>
      {value.cap !== null ? (
        <div
          role="meter"
          aria-label={`${label} used`}
          aria-valuemin={0}
          aria-valuemax={value.cap}
          aria-valuenow={value.used}
          className="h-1.5 w-full overflow-hidden rounded-full bg-sunken"
        >
          <div className={cn("h-full rounded-full", ratio >= 0.9 ? "bg-accent" : "bg-fg")} style={{ width: `${Math.max(ratio * 100, ratio > 0 ? 2 : 0)}%` }} />
        </div>
      ) : null}
    </div>
  );
}
