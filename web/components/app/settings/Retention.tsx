import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { Section } from "@/components/app/PageParts";
import { RetentionForm } from "@/components/app/settings/RetentionForm";
import { getRetention } from "@/lib/audit";
import { retentionLabel } from "@/lib/audit-format";
import { formatTimestamp } from "@/lib/format";

/**
 * Settings section: audit retention (workspace_settings.audit_retention_days).
 * Only the owner can change it. Rows older than the setting are deleted by the
 * scheduled `migrate prune-audit` job, which runs as the database owner and
 * records each run; the gateway itself can never delete audit rows.
 */
export async function Retention() {
  const info = await getRetention();
  return (
    <Section
      title="Audit retention"
      description="How long tool-call and admin-change rows are kept. Older rows are deleted by a daily scheduled job; until it runs, nothing is removed."
    >
      {info.ok ? (
        <div className="flex flex-col gap-4">
          <dl className="grid grid-cols-[9rem_minmax(0,1fr)] gap-y-2 text-sm">
            <dt className="text-muted">Kept for</dt>
            <dd className="text-fg">{retentionLabel(info.data.retention_days)}</dd>
            <dt className="text-muted">Oldest row</dt>
            <dd className="text-fg">{info.data.oldest_event ? formatTimestamp(info.data.oldest_event) : "No rows yet"}</dd>
            <dt className="text-muted">Last prune</dt>
            <dd className="text-fg">
              {info.data.last_prune
                ? `${formatTimestamp(info.data.last_prune.started_at)}: ${info.data.last_prune.deleted_events.toLocaleString("en-US")} rows older than ${formatTimestamp(info.data.last_prune.cutoff)}${info.data.last_prune.finished_at ? "" : " (did not finish)"}`
                : "Never"}
            </dd>
          </dl>
          <RetentionForm days={info.data.retention_days} />
        </div>
      ) : (
        <ApiProblem status={info.status} error={info.error} next="/app/settings" />
      )}
    </Section>
  );
}
