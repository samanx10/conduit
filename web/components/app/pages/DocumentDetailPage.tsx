import { ArrowLeft, Search } from "lucide-react";
import Link from "next/link";
import { notFound } from "next/navigation";
import { Suspense } from "react";

import { DemoLock } from "@/components/app/DemoLock";
import { DeleteDocumentButton } from "@/components/app/knowledge/DeleteDocumentButton";
import { DocumentAclEditor } from "@/components/app/knowledge/DocumentAclEditor";
import { PassagesList } from "@/components/app/knowledge/PassagesList";
import { RefreshWhilePending } from "@/components/app/knowledge/RefreshWhilePending";
import { RetryDocumentButton } from "@/components/app/knowledge/RetryDocumentButton";
import { GatewayUnreachable } from "@/components/app/pages/DocumentsPage";
import { PageHeader, Section, StatStrip } from "@/components/app/PageParts";
import { DocumentStatusDot, IngestJobStatusDot, Tag } from "@/components/app/StatusBadge";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { buttonVariants } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { canReingest, type DocumentDetail, formatBytes, hasOpenWork, JOB_KIND_LABEL } from "@/lib/document-format";
import { getDocument, isDocumentId, listPassages, myTeams } from "@/lib/documents";
import { formatCount, formatTimestamp, plural } from "@/lib/format";
import { listGroups } from "@/lib/workspace-db";

/**
 * One document (audit CUX-19): what the worker made of it (quality report,
 * the passages search ranks, each with its section path), who can see it,
 * and every ingest job it has had. A document the caller can't see is a 404,
 * the same as one that doesn't exist.
 */
export async function DocumentDetailPage({ user, id }: { user: WorkspaceUser; id: string }) {
  if (!isDocumentId(id)) notFound();
  const res = await getDocument(id);
  if (!res.ok) {
    if (res.status === 404) notFound();
    return <GatewayUnreachable error={res.error} status={res.status} code={res.code} requestId={res.requestId} next={`/app/documents/${id}`} />;
  }
  const doc = res.data;
  const failed = doc.status === "failed";
  return (
    <>
      <RefreshWhilePending active={hasOpenWork([doc])} />
      <PageHeader
        eyebrow={
          <Link href="/app/documents" className="inline-flex items-center gap-1 hover:text-fg">
            <ArrowLeft className="size-3.5" aria-hidden="true" />
            Documents
          </Link>
        }
        title={doc.title}
        description={
          <span className="flex flex-wrap items-center gap-3">
            <DocumentStatusDot status={doc.status} />
            <span>{formatBytes(doc.size_bytes)}</span>
            <span>Uploaded {formatTimestamp(doc.created_at)}</span>
            {doc.sample ? <Tag>sample</Tag> : null}
          </span>
        }
        actions={
          <>
            {doc.status === "ready" ? (
              <Link
                href={`/app/retrieval?doc=${encodeURIComponent(doc.id)}`}
                className={buttonVariants({ variant: "secondary" })}
              >
                <Search />
                Search within
              </Link>
            ) : null}
            {canReingest(doc) ? (
              <DemoLock min="member">
                <RetryDocumentButton documentId={doc.id} title={doc.title} label={failed ? "Retry" : "Re-ingest"} />
              </DemoLock>
            ) : null}
            <DemoLock min="admin" hint={false}>
              <DeleteDocumentButton documentId={doc.id} title={doc.title} afterDelete="/app/documents" />
            </DemoLock>
          </>
        }
      />
      {failed && (doc.error ?? doc.job_error) ? (
        <p role="alert" className="mb-8 rounded-md border border-fail/30 bg-fail-soft p-3 text-sm text-fail">
          {doc.error ?? doc.job_error}
        </p>
      ) : null}
      <StatStrip
        stats={[
          { label: "Pages", value: doc.page_count === null ? "—" : formatCount(doc.page_count) },
          { label: "Passages", value: formatCount(doc.chunks) },
          { label: "Characters", value: doc.quality?.characters === undefined ? "—" : formatCount(doc.quality.characters) },
          { label: "Warnings", value: formatCount(doc.quality?.warnings?.length ?? 0) },
        ]}
      />
      <div className="mt-10">
        <Section title="Quality" description="What the worker checked before the passages could be searched.">
          <QualityReport doc={doc} />
        </Section>
        <Section
          title="Visible to"
          description="Search, answers and agents only use this document for people in these teams."
        >
          <Suspense fallback={<Skeleton className="h-8 w-48" />}>
            <AclSection doc={doc} user={user} />
          </Suspense>
        </Section>
        <Section title="Ingest history" description="Every job this document has had, newest first.">
          <JobHistory doc={doc} />
        </Section>
        <Section
          title="Passages"
          description="The chunks search ranks and answers cite, in document order, with the section each came from."
        >
          <Suspense fallback={<Skeleton className="h-48 w-full" />}>
            <Passages id={doc.id} />
          </Suspense>
        </Section>
        <p className="mt-2 text-xs text-dim">
          {doc.content_sha256 ? (
            <>
              SHA-256 <span className="font-mono break-all">{doc.content_sha256}</span>
            </>
          ) : null}
          {user.isDemo ? " · The demo workspace is read-only." : null}
        </p>
      </div>
    </>
  );
}

function QualityReport({ doc }: { doc: DocumentDetail }) {
  const q = doc.quality;
  if (!q) {
    return (
      <p className="text-sm text-muted">
        {doc.status === "failed" ? "No report: the document failed before it was read." : "The report appears once ingestion finishes."}
      </p>
    );
  }
  const warnings = q.warnings ?? [];
  const details: Array<[string, number[] | undefined]> = [
    ["Empty pages", q.empty_pages],
    ["Short passages", q.short_chunks],
    ["Near-duplicate passages", q.near_duplicate_chunks],
  ];
  return (
    <div className="flex flex-col gap-4">
      {warnings.length ? (
        <ul className="flex flex-col gap-1.5 text-sm text-fg">
          {warnings.map((w) => (
            <li key={w} className="flex gap-2">
              <span aria-hidden="true" className="mt-2 size-1.5 shrink-0 rounded-full bg-warn" />
              {w}
            </li>
          ))}
        </ul>
      ) : (
        <p className="text-sm text-fg">Clean: every page had text and no passage repeats another.</p>
      )}
      <dl className="grid grid-cols-[auto_1fr] gap-x-6 gap-y-1.5 text-13">
        {details.map(([label, list]) => (
          <div key={label} className="contents">
            <dt className="text-muted">{label}</dt>
            <dd className="font-mono text-xs text-fg">
              {list && list.length ? list.slice(0, 30).join(", ") + (list.length > 30 ? `, and ${list.length - 30} more` : "") : "none"}
            </dd>
          </div>
        ))}
      </dl>
    </div>
  );
}

async function AclSection({ doc, user }: { doc: DocumentDetail; user: WorkspaceUser }) {
  const [teams, groups] = await Promise.all([myTeams(), user.isDemo ? [] : listGroups(user.workspaceId)]);
  return <DocumentAclEditor documentId={doc.id} acl={doc.acl} teams={teams} workspaceTeams={groups.map((g) => g.slug)} />;
}

function JobHistory({ doc }: { doc: DocumentDetail }) {
  if (doc.jobs.length === 0) return <p className="text-sm text-muted">No ingest jobs.</p>;
  return (
    <Table>
      <TableHeader>
        <TableRow className="hover:bg-transparent">
          <TableHead>Job</TableHead>
          <TableHead>Kind</TableHead>
          <TableHead>Status</TableHead>
          <TableHead className="text-right">Attempts</TableHead>
          <TableHead>Queued</TableHead>
          <TableHead>Last error</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {doc.jobs.map((job) => (
          <TableRow key={job.id} className="align-top">
            <TableCell className="font-mono text-xs text-muted">#{job.id}</TableCell>
            <TableCell>{JOB_KIND_LABEL[job.kind] ?? job.kind}</TableCell>
            <TableCell>
              <IngestJobStatusDot status={job.status} />
            </TableCell>
            <TableCell className="text-right font-mono text-xs text-muted">{job.attempts}</TableCell>
            <TableCell className="font-mono text-xs text-muted">{formatTimestamp(job.created_at)}</TableCell>
            <TableCell className="max-w-72 text-xs whitespace-normal text-muted">{job.last_error ?? "—"}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

async function Passages({ id }: { id: string }) {
  const res = await listPassages(id);
  if (!res.ok) return <p className="text-sm text-muted">The passages could not be loaded ({res.error}).</p>;
  return (
    <>
      <p className="mb-3 text-xs text-muted">
        {res.data.next_cursor ? `The first ${plural(res.data.passages.length, "passage")}.` : plural(res.data.passages.length, "passage")}
      </p>
      <PassagesList documentId={id} initial={res.data} />
    </>
  );
}
