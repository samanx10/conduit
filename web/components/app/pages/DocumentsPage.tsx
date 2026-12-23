import { FileText } from "lucide-react";
import { Suspense } from "react";

import { DeleteDocumentButton } from "@/components/app/knowledge/DeleteDocumentButton";
import { RefreshWhilePending } from "@/components/app/knowledge/RefreshWhilePending";
import { UploadDocument } from "@/components/app/knowledge/UploadDocument";
import { EmptyState, PageHeader } from "@/components/app/PageParts";
import { DocumentStatusDot, IngestJobStatusDot } from "@/components/app/StatusBadge";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { Skeleton } from "@/components/ui/skeleton";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { type DocumentRow, listDocuments } from "@/lib/documents";
import { product } from "@/lib/product";

/**
 * What the gateway holds for this tenant: every document, its ingest job and the
 * quality report the worker wrote. Uploading queues a job; the page re-renders
 * while any job is open, so queued, running, done and failed show as they happen.
 * Members can delete a document; the shared demo workspace is read-only, so demo
 * sign-ins get no delete column at all.
 */
export function DocumentsPage({ user }: { user: WorkspaceUser }) {
  return (
    <>
      <PageHeader
        eyebrow={user.workspaceName}
        title="Documents"
        description="Each document's extraction quality, checked before it can become a bad answer."
        actions={<UploadDocument />}
      />
      <Suspense fallback={<Skeleton className="h-48 w-full" />}>
        <Documents canDelete={!user.isDemo} />
      </Suspense>
    </>
  );
}

async function Documents({ canDelete }: { canDelete: boolean }) {
  const result = await listDocuments();
  if (!result.ok) return <GatewayUnreachable error={result.error} status={result.status} />;
  const documents = result.data.documents;
  if (documents.length === 0) return <NoDocuments sampleRequested={false} />;
  const open = documents.some((d) => d.job_status === "queued" || d.job_status === "running");
  return (
    <>
      <RefreshWhilePending active={open} />
      <DocumentsTable documents={documents} canDelete={canDelete} />
    </>
  );
}

export function DocumentsTable({ documents, canDelete = false }: { documents: DocumentRow[]; canDelete?: boolean }) {
  return (
    <Table>
      <TableHeader>
        <TableRow className="hover:bg-transparent">
          <TableHead>Title</TableHead>
          <TableHead>Status</TableHead>
          <TableHead>Ingest job</TableHead>
          <TableHead className="text-right">Pages</TableHead>
          <TableHead className="text-right">Chunks</TableHead>
          <TableHead>Quality</TableHead>
          {canDelete ? (
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          ) : null}
        </TableRow>
      </TableHeader>
      <TableBody>
        {documents.map((doc) => (
          <TableRow key={doc.id} className="align-top">
            <TableCell className="text-fg">{doc.title}</TableCell>
            <TableCell>
              <DocumentStatusDot status={doc.status} />
            </TableCell>
            <TableCell>{doc.job_status ? <IngestJobStatusDot status={doc.job_status} /> : "—"}</TableCell>
            <TableCell className="text-right font-mono text-xs text-muted">{doc.page_count ?? "—"}</TableCell>
            <TableCell className="text-right font-mono text-xs text-muted">{doc.chunks}</TableCell>
            <TableCell className="text-xs whitespace-normal text-muted">
              {doc.error ?? doc.job_error ?? (doc.quality?.warnings?.length ? doc.quality.warnings.join("; ") : doc.status === "ready" ? "clean" : "—")}
            </TableCell>
            {canDelete ? (
              <TableCell className="text-right">
                <DeleteDocumentButton documentId={doc.id} title={doc.title} />
              </TableCell>
            ) : null}
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

export function NoDocuments({ sampleRequested }: { sampleRequested: boolean }) {
  return (
    <EmptyState
      icon={<FileText />}
      title={product.emptyState.title}
      description={
        <>
          {sampleRequested ? "Noted. " : null}
          {product.emptyState.description} Upload a PDF, Markdown or text file above, or load the
          sample corpus from a terminal:
          <code className="mt-4 block rounded-sm bg-sunken p-3 text-left font-mono text-xs whitespace-pre text-fg">
            {`cd ingest\nuv run python -m ingest.seed\nuv run python -m ingest.worker --drain`}
          </code>
        </>
      }
    />
  );
}

export function GatewayUnreachable({ error, status }: { error: string; status: number | null }) {
  return (
    <p className="rounded-md border border-line p-4 text-sm text-muted">
      Gateway not reachable ({error}
      {status ? `, ${status}` : ""}). Start it with <code className="font-mono text-xs text-fg">go run ./cmd/gateway</code>{" "}
      in <code className="font-mono text-xs text-fg">gateway/</code>.
    </p>
  );
}
