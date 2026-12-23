import { DemoLock } from "@/components/app/DemoLock";
import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { SpaceBadge } from "@/components/app/knowledge/SpaceBadge";
import { LiveRefresh } from "@/components/app/LiveRefresh";
import { Section } from "@/components/app/PageParts";
import { EmbeddingsForm, EmbeddingsKeyLine, ReembedActions } from "@/components/app/settings/EmbeddingsControls";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { apiGet } from "@/lib/api";
import { type EmbeddingsStatus, gateLine, progressLine, progressRatio, reembedActive, spaceLabel } from "@/lib/embeddings-format";
import { formatCount, plural } from "@/lib/format";
import { roleAtLeast } from "@/lib/workspace-role";

/**
 * Settings → Search embeddings (Phase 8 W5, ADR-009): which model turns this
 * workspace's documents and questions into vectors, the re-embed when an
 * admin changes it, and the workspace's own provider key. Everyone sees the
 * current choice; admins change it.
 */
export async function EmbeddingsSection({ user }: { user: WorkspaceUser }) {
  const res = await apiGet<EmbeddingsStatus>("/v1/settings/embeddings");
  return (
    <Section
      title="Search embeddings"
      description="How documents and questions are turned into vectors for search. Keyword search works the same with every option."
    >
      {res.ok ? (
        <EmbeddingsBody status={res.data} canEdit={roleAtLeast(user.workspaceRole, "admin") && !user.isDemo} />
      ) : (
        <ApiProblem status={res.status} error={res.error} code={res.code} requestId={res.requestId} next="/app/settings" />
      )}
    </Section>
  );
}

function EmbeddingsBody({ status, canEdit }: { status: EmbeddingsStatus; canEdit: boolean }) {
  const p = status.reembed;
  const active = reembedActive(p);
  return (
    <div className="flex flex-col gap-6">
      <LiveRefresh active={active} everyMs={3000} />
      <dl className="grid grid-cols-[8rem_minmax(0,1fr)] items-start gap-y-3 text-sm">
        <dt className="text-muted">Searching with</dt>
        <dd className="flex flex-col gap-1">
          <SpaceBadge space={status.active.name} />
          <span className="text-xs text-muted">{gateLine(status.active)}</span>
        </dd>
        {status.degraded_searches > 0 ? (
          <>
            <dt className="text-muted">Keyword only</dt>
            <dd className="text-xs text-muted">
              {formatCount(status.degraded_searches)} {plural(status.degraded_searches, "search", "searches")} since the
              gateway started ran on keywords alone because the embeddings provider didn&apos;t answer. Search keeps working
              while it&apos;s down; Ask refuses more often.
            </dd>
          </>
        ) : null}
      </dl>

      {status.next && p ? (
        <div className="flex flex-col gap-2 rounded-md border border-line bg-surface p-4" aria-live="polite">
          <p className="text-sm text-fg">
            Moving to {spaceLabel(status.next.name)}. Search uses {spaceLabel(status.active.name)} until every document is
            done.
          </p>
          <div
            role="progressbar"
            aria-label={`Re-embedding for ${spaceLabel(status.next.name)}`}
            aria-valuemin={0}
            aria-valuemax={p.total}
            aria-valuenow={p.done}
            aria-valuetext={progressLine(p)}
            className="h-1.5 w-full overflow-hidden rounded-full bg-sunken"
          >
            <div className="h-full rounded-full bg-fg" style={{ width: `${Math.round(progressRatio(p) * 100)}%` }} />
          </div>
          <p className="text-xs text-muted">{progressLine(p)}</p>
          {p.failed > 0 && p.last_error ? (
            <p className="text-xs text-danger">
              Last error: <span className="font-mono">{p.last_error}</span>
            </p>
          ) : null}
          {canEdit ? (
            <DemoLock min="admin">
              <ReembedActions active={status.active.name} next={status.next.name} failed={p.failed > 0} />
            </DemoLock>
          ) : null}
        </div>
      ) : null}

      {status.key.configured ? <EmbeddingsKeyLine embeddingsKey={status.key} canEdit={canEdit} /> : null}

      {canEdit ? (
        <DemoLock min="admin" className="w-full">
          <EmbeddingsForm status={status} />
        </DemoLock>
      ) : (
        <p className="text-xs text-muted">Admins can change this.</p>
      )}
    </div>
  );
}
