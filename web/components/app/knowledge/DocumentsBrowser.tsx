"use client";

import { Search } from "lucide-react";
import Link from "next/link";
import { usePathname, useRouter } from "next/navigation";
import { useState, useTransition } from "react";

import { FilteredList } from "@/components/app/FilteredList";
import { DeleteDocumentButton } from "@/components/app/knowledge/DeleteDocumentButton";
import { RefreshWhilePending } from "@/components/app/knowledge/RefreshWhilePending";
import { RetryDocumentButton } from "@/components/app/knowledge/RetryDocumentButton";
import { DocumentStatusDot, IngestJobStatusDot, Tag } from "@/components/app/StatusBadge";
import { useCan } from "@/components/app/WorkspaceProvider";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import type { DocumentStatus } from "@/lib/decisions";
import {
  aclLabel,
  canReingest,
  DOCUMENT_STATUSES,
  type DocumentPage,
  type DocumentRow,
  hasOpenWork,
  qualitySummary,
  STATUS_LABEL,
} from "@/lib/document-format";
import { loadDocuments } from "@/lib/knowledge-actions";

const FILTERS = DOCUMENT_STATUSES.map((s) => ({ value: s, label: STATUS_LABEL[s] }));

/**
 * The Documents table: status chips with counts over every page, a title
 * search, newest first, "Load more" for older pages. Filters live in the URL
 * (?status=failed&q=policy), so the server renders the first page and a
 * reload or a shared link shows the same view. While any listed document has
 * work open, the page refreshes; the pages loaded beyond the first are kept.
 */
export function DocumentsBrowser({
  initial,
  status,
  q,
}: {
  initial: DocumentPage;
  status: DocumentStatus | "";
  q: string;
}) {
  const router = useRouter();
  const pathname = usePathname();
  const canRetry = useCan("member");
  const canDelete = useCan("admin");
  const [rows, setRows] = useState<DocumentRow[]>(initial.documents);
  const [cursor, setCursor] = useState<string | null>(initial.next_cursor);
  const [seen, setSeen] = useState(initial);
  const [search, setSearch] = useState(q);
  const [error, setError] = useState<string | null>(null);
  const [navigating, startNavigation] = useTransition();
  const [loadingMore, startLoadMore] = useTransition();

  // A refresh or a filter change re-renders the first page. Keep any older
  // pages already loaded, dropping rows the new first page now holds (a
  // filter change empties the list first, so it starts over).
  if (seen !== initial) {
    const extra = rows.slice(seen.documents.length);
    const fresh = new Set(initial.documents.map((d) => d.id));
    setSeen(initial);
    setRows([...initial.documents, ...extra.filter((d) => !fresh.has(d.id))]);
    if (extra.length === 0) setCursor(initial.next_cursor);
  }

  function navigate(next: { status?: string; q?: string }) {
    const params = new URLSearchParams();
    const s = next.status ?? status;
    const query = (next.q ?? q).trim();
    if (s) params.set("status", s);
    if (query) params.set("q", query);
    const qs = params.toString();
    if (next.q !== undefined) setSearch(next.q);
    if (s === status && query === q) return;
    setError(null);
    // A new view starts from its first page.
    setRows([]);
    startNavigation(() => router.replace(qs ? `${pathname}?${qs}` : pathname, { scroll: false }));
  }

  function loadMore() {
    if (!cursor) return;
    startLoadMore(async () => {
      const res = await loadDocuments({ status, q, cursor });
      if (!res.ok) {
        setError(res.error);
        return;
      }
      setError(null);
      setRows((prev) => {
        const have = new Set(prev.map((d) => d.id));
        return [...prev, ...res.data.documents.filter((d) => !have.has(d.id))];
      });
      setCursor(res.data.next_cursor);
    });
  }

  const shownRows = navigating ? [] : rows;
  const matching = status ? (initial.counts[status] ?? 0) : initial.total;

  return (
    <div className="flex flex-col gap-3">
      <RefreshWhilePending active={hasOpenWork(rows)} />
      <FilteredList
        label="documents"
        filters={FILTERS}
        active={status}
        onActiveChange={(value) => navigate({ status: value })}
        counts={initial.counts}
        total={Object.values(initial.counts).reduce((a, b) => a + b, 0)}
        toolbar={
          <form
            role="search"
            className="flex items-center gap-1.5"
            onSubmit={(e) => {
              e.preventDefault();
              navigate({ q: search });
            }}
          >
            <label htmlFor="document-search" className="sr-only">
              Search titles
            </label>
            <Input
              id="document-search"
              type="search"
              value={search}
              maxLength={200}
              placeholder="Search titles"
              onChange={(e) => setSearch(e.target.value)}
              className="h-7 w-48 text-13"
            />
            <Button type="submit" size="icon-sm" variant="ghost" aria-label="Search">
              {navigating ? <Spinner /> : <Search />}
            </Button>
          </form>
        }
      >
        {navigating ? (
          <p className="flex items-center gap-2 p-4 text-sm text-muted">
            <Spinner /> Loading
          </p>
        ) : shownRows.length === 0 ? (
          <p className="flex flex-wrap items-center gap-3 p-4 text-sm text-muted">
            {q ? `No documents match "${q}"${status ? ` among ${STATUS_LABEL[status].toLowerCase()} ones` : ""}.` : "No documents with this status."}
            <Button variant="link" onClick={() => navigate({ status: "", q: "" })}>
              Show all documents
            </Button>
          </p>
        ) : (
          <DocumentsTable documents={shownRows} canRetry={canRetry} canDelete={canDelete} />
        )}
      </FilteredList>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="text-xs text-muted">
          {shownRows.length > 0 ? `Showing ${shownRows.length} of ${matching}` : null}
        </p>
        {cursor && !navigating ? (
          <Button size="sm" onClick={loadMore} disabled={loadingMore}>
            {loadingMore ? <Spinner /> : null}
            Load more
          </Button>
        ) : null}
      </div>
      <p role="alert" className="text-sm text-danger empty:hidden">
        {error}
      </p>
    </div>
  );
}

export function DocumentsTable({
  documents,
  canRetry = false,
  canDelete = false,
}: {
  documents: DocumentRow[];
  canRetry?: boolean;
  canDelete?: boolean;
}) {
  const actions = canRetry || canDelete;
  return (
    <Table>
      <TableHeader>
        <TableRow className="hover:bg-transparent">
          <TableHead>Title</TableHead>
          <TableHead>Visible to</TableHead>
          <TableHead>Status</TableHead>
          <TableHead>Ingest job</TableHead>
          <TableHead className="text-right">Pages</TableHead>
          <TableHead className="text-right">Chunks</TableHead>
          <TableHead>Quality</TableHead>
          {actions ? (
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          ) : null}
        </TableRow>
      </TableHeader>
      <TableBody>
        {documents.map((doc) => {
          const quality = qualitySummary(doc);
          return (
            <TableRow key={doc.id} className="align-top">
              <TableCell>
                <span className="flex flex-wrap items-center gap-2">
                  <Link
                    href={`/app/documents/${doc.id}`}
                    className="text-fg underline-offset-4 hover:text-accent hover:underline"
                  >
                    {doc.title}
                  </Link>
                  {doc.sample ? <Tag>sample</Tag> : null}
                </span>
              </TableCell>
              <TableCell className={doc.acl.length ? "text-fg" : "text-muted"}>{aclLabel(doc.acl)}</TableCell>
              <TableCell>
                <DocumentStatusDot status={doc.status} />
              </TableCell>
              <TableCell>{doc.job_status ? <IngestJobStatusDot status={doc.job_status} /> : "—"}</TableCell>
              <TableCell className="text-right font-mono text-xs text-muted">{doc.page_count ?? "—"}</TableCell>
              <TableCell className="text-right font-mono text-xs text-muted">{doc.chunks}</TableCell>
              <TableCell className="max-w-64 text-xs whitespace-normal text-muted">
                {quality.text}
                {quality.more > 0 ? (
                  <>
                    {" "}
                    <Link href={`/app/documents/${doc.id}`} className="text-accent underline-offset-4 hover:underline">
                      +{quality.more} more
                    </Link>
                  </>
                ) : null}
              </TableCell>
              {actions ? (
                <TableCell className="text-right">
                  <div className="flex flex-wrap items-center justify-end gap-1">
                    {canRetry && doc.status === "failed" && canReingest(doc) ? (
                      <RetryDocumentButton documentId={doc.id} title={doc.title} />
                    ) : null}
                    {canDelete ? <DeleteDocumentButton documentId={doc.id} title={doc.title} /> : null}
                  </div>
                </TableCell>
              ) : null}
            </TableRow>
          );
        })}
      </TableBody>
    </Table>
  );
}
