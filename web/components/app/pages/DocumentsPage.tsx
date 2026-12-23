import { FileText } from "lucide-react";
import { Suspense } from "react";

import { DemoLock } from "@/components/app/DemoLock";
import { ApiProblem } from "@/components/app/governance/ApiProblem";
import { DeletionsList } from "@/components/app/knowledge/DeletionsList";
import { DocumentsBrowser } from "@/components/app/knowledge/DocumentsBrowser";
import { DocumentsTabs } from "@/components/app/knowledge/DocumentsTabs";
import { LoadSampleButton } from "@/components/app/knowledge/LoadSampleButton";
import { UploadQueue } from "@/components/app/knowledge/UploadQueue";
import { EmptyState, PageHeader } from "@/components/app/PageParts";
import type { WorkspaceUser } from "@/components/app/WorkspaceGate";
import { Skeleton } from "@/components/ui/skeleton";
import type { DocumentStatus } from "@/lib/decisions";
import { isDocumentStatus, type Usage, type UploadAllowance, usageLines } from "@/lib/document-format";
import { getSampleStatus, listDeletions, listDocuments, myTeams } from "@/lib/documents";
import { cn } from "@/lib/utils";

export type DocumentsSearch = { status?: string | string[]; q?: string | string[]; view?: string | string[] };

const one = (v: string | string[] | undefined) => (Array.isArray(v) ? v[0] : v) ?? "";

/**
 * What the gateway holds for this workspace: every document, its ingest job and
 * the quality report the worker wrote, paged and filterable, plus the trace of
 * deleted ones. Uploading queues jobs; the table refreshes while any is open.
 * Members upload and retry; admins delete and change who can see a document;
 * the shared demo workspace is read-only.
 */
export async function DocumentsPage({ user, searchParams }: { user: WorkspaceUser; searchParams: Promise<DocumentsSearch> }) {
  const params = await searchParams;
  const view = one(params.view) === "deleted" ? "deleted" : "documents";
  const raw = one(params.status);
  const status: DocumentStatus | "" = isDocumentStatus(raw) ? raw : "";
  const q = one(params.q).slice(0, 200);
  return (
    <>
      <PageHeader
        eyebrow={user.workspaceName}
        title="Documents"
        description="Each document's extraction quality, checked before it can become a bad answer."
      />
      <Suspense fallback={<Skeleton className="h-64 w-full" />}>
        <Documents view={view} status={status} q={q} />
      </Suspense>
    </>
  );
}

async function Documents({ view, status, q }: { view: "documents" | "deleted"; status: DocumentStatus | ""; q: string }) {
  const [result, teams] = await Promise.all([listDocuments({ status, q }), myTeams()]);
  if (!result.ok) return <GatewayUnreachable error={result.error} status={result.status} code={result.code} requestId={result.requestId} />;
  const page = result.data;
  const empty = page.usage.documents === 0;

  return (
    <div className="flex flex-col gap-6">
      <DemoLock min="member" className="w-full">
        <UploadQueue teams={teams} maxBytes={page.max_upload_bytes || undefined} />
      </DemoLock>
      <UsageStrip usage={page.usage} uploads={page.uploads} />
      <DocumentsTabs view={view} />
      {view === "deleted" ? (
        <Deletions />
      ) : empty ? (
        <NoDocuments />
      ) : (
        <DocumentsBrowser initial={page} status={status} q={q} />
      )}
    </div>
  );
}

async function Deletions() {
  const res = await listDeletions();
  if (!res.ok) return <GatewayUnreachable error={res.error} status={res.status} code={res.code} requestId={res.requestId} />;
  return <DeletionsList initial={res.data} />;
}

/** The workspace's storage against its caps, and the caller's uploads left this hour. */
export function UsageStrip({ usage, uploads }: { usage: Usage; uploads: UploadAllowance | null }) {
  return (
    <ul aria-label="Workspace usage" className="flex flex-wrap gap-x-5 gap-y-1 text-xs">
      {usageLines(usage, uploads).map((line) => (
        <li
          key={line.label}
          className={cn(line.tone === "full" ? "text-danger" : line.tone === "near" ? "text-accent" : "text-muted")}
        >
          {line.label}
          {line.tone === "full" ? <span className="sr-only"> (at the limit)</span> : null}
        </li>
      ))}
    </ul>
  );
}

/** No documents yet: load the sample corpus, or upload above. */
export async function NoDocuments() {
  const sample = await getSampleStatus();
  return (
    <EmptyState
      icon={<FileText />}
      title="No documents yet"
      description={
        <>
          Upload PDFs, Markdown or text files above, or load twelve sample documents from Acme, a made-up company, to
          try cited answers, the retrieval debugger and tool grants.
          {process.env.NODE_ENV === "development" ? (
            <span className="mt-3 block text-xs text-dim">
              Dev: the ingest worker does the loading (
              <code className="font-mono text-fg">uv run python -m ingest.worker</code> in{" "}
              <code className="font-mono">ingest/</code>).
            </span>
          ) : null}
        </>
      }
      action={
        <DemoLock min="member">
          <LoadSampleButton initial={sample.ok ? sample.data : null} />
        </DemoLock>
      }
    />
  );
}

/**
 * A failed gateway read on the documents pages: the shell's ApiProblem, so
 * the copy, the Retry button and the reference id match every other page.
 */
export function GatewayUnreachable({
  error,
  status,
  code,
  requestId,
  next = "/app/documents",
}: {
  error: string;
  status: number | null;
  code?: string | null;
  requestId?: string | null;
  next?: string;
}) {
  return <ApiProblem status={status} error={error} code={code} requestId={requestId} next={next} />;
}
