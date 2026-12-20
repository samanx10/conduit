import { FileText } from "lucide-react";
import { Suspense } from "react";

import { EmptyState, PageHeader } from "@/components/app/PageParts";
import { DocumentStatusDot } from "@/components/app/StatusBadge";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { Skeleton } from "@/components/ui/skeleton";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { type DocumentRow, listDocuments } from "@/lib/documents";
import { product } from "@/lib/product";

/**
 * What the gateway holds for this tenant: every document the worker ingested, with
 * the quality report it wrote. Loading the corpus is still a command, not a button,
 * so the empty state says so rather than offering an action that does nothing.
 */
export function DocumentsPage({ user }: { user: WorkspaceUser }) {
  return (
    <>
      <PageHeader
        eyebrow={user.workspaceName}
        title="Documents"
        description="Each document's extraction quality, checked before it can become a bad answer."
      />
      <Suspense fallback={<Skeleton className="h-48 w-full" />}>
        <Documents />
      </Suspense>
    </>
  );
}

async function Documents() {
  const result = await listDocuments();
  if (!result.ok) return <GatewayUnreachable error={result.error} status={result.status} />;
  const documents = result.data.documents;
  if (documents.length === 0) return <NoDocuments sampleRequested={false} />;
  return <DocumentsTable documents={documents} />;
}

export function DocumentsTable({ documents }: { documents: DocumentRow[] }) {
  return (
    <Table>
      <TableHeader>
        <TableRow className="hover:bg-transparent">
          <TableHead>Title</TableHead>
          <TableHead>Status</TableHead>
          <TableHead className="text-right">Pages</TableHead>
          <TableHead className="text-right">Chunks</TableHead>
          <TableHead>Quality</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {documents.map((doc) => (
          <TableRow key={doc.id} className="align-top">
            <TableCell className="text-fg">{doc.title}</TableCell>
            <TableCell>
              <DocumentStatusDot status={doc.status} />
            </TableCell>
            <TableCell className="text-right font-mono text-xs text-muted">{doc.page_count ?? "—"}</TableCell>
            <TableCell className="text-right font-mono text-xs text-muted">{doc.chunks}</TableCell>
            <TableCell className="text-xs whitespace-normal text-muted">
              {doc.error ?? (doc.quality?.warnings?.length ? doc.quality.warnings.join("; ") : "clean")}
            </TableCell>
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
          {product.emptyState.description} Upload from the browser lands with the gateway&apos;s ingest
          endpoint; until then, load it from a terminal:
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
