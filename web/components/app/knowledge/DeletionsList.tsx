"use client";

import { useState, useTransition } from "react";

import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/spinner";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { type Deletion, type DeletionPage, formatBytes } from "@/lib/document-format";
import { formatTimestamp } from "@/lib/format";
import { loadDeletions } from "@/lib/knowledge-actions";

/**
 * Who deleted what, and when (audit CPR-19). The trace keeps a deleted
 * document's title and size, never its text. A row is shown only to people
 * who could see the document; newest first, "Load more" for older ones.
 */
export function DeletionsList({ initial }: { initial: DeletionPage }) {
  const [rows, setRows] = useState<Deletion[]>(initial.deletions);
  const [cursor, setCursor] = useState<number | null>(initial.next_cursor);
  const [error, setError] = useState<string | null>(null);
  const [pending, startTransition] = useTransition();

  if (rows.length === 0) {
    return <p className="rounded-md border border-line p-4 text-sm text-muted">No document has been deleted in this workspace.</p>;
  }
  return (
    <div className="flex flex-col gap-3">
      <Table>
        <TableHeader>
          <TableRow className="hover:bg-transparent">
            <TableHead>Title</TableHead>
            <TableHead>Deleted by</TableHead>
            <TableHead>When</TableHead>
            <TableHead className="text-right">Size</TableHead>
            <TableHead className="text-right">Chunks</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((d) => (
            <TableRow key={d.id}>
              <TableCell className="text-fg">{d.title}</TableCell>
              <TableCell>
                {d.actor_name || <span className="font-mono text-xs text-muted">{d.actor}</span>}
              </TableCell>
              <TableCell className="font-mono text-xs text-muted">{formatTimestamp(d.deleted_at)}</TableCell>
              <TableCell className="text-right font-mono text-xs text-muted">{formatBytes(d.size_bytes)}</TableCell>
              <TableCell className="text-right font-mono text-xs text-muted">{d.chunks}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      {cursor ? (
        <div>
          <Button
            size="sm"
            disabled={pending}
            onClick={() =>
              startTransition(async () => {
                const res = await loadDeletions(cursor);
                if (!res.ok) {
                  setError(res.error);
                  return;
                }
                setError(null);
                setRows((prev) => [...prev, ...res.data.deletions]);
                setCursor(res.data.next_cursor);
              })
            }
          >
            {pending ? <Spinner /> : null}
            Load more
          </Button>
        </div>
      ) : null}
      <p role="alert" className="text-sm text-danger empty:hidden">
        {error}
      </p>
    </div>
  );
}
