"use client";

import { useState, useTransition } from "react";

import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/spinner";
import type { Passage, PassagePage } from "@/lib/document-format";
import { loadPassages } from "@/lib/knowledge-actions";

/**
 * A document's passages in order, each with the section path the chunker gave
 * it and its citation id: exactly what search ranks and answers cite.
 */
export function PassagesList({ documentId, initial }: { documentId: string; initial: PassagePage }) {
  const [rows, setRows] = useState<Passage[]>(initial.passages);
  const [cursor, setCursor] = useState<string | null>(initial.next_cursor);
  const [error, setError] = useState<string | null>(null);
  const [pending, startTransition] = useTransition();

  if (rows.length === 0) {
    return <p className="text-sm text-muted">No passages: the document has not been ingested yet, or nothing could be read from it.</p>;
  }
  return (
    <div className="flex flex-col gap-3">
      <ol className="divide-y divide-line rounded-md border border-line bg-surface">
        {rows.map((p) => (
          <li key={p.chunk_id} className="flex flex-col gap-1.5 p-3">
            <p className="flex flex-wrap items-baseline gap-x-3 gap-y-1 text-xs text-muted">
              <span className="text-fg">{p.section ?? "No section"}</span>
              {p.page ? <span>p. {p.page}</span> : null}
              <span className="ml-auto font-mono text-dim">{p.chunk_id}</span>
            </p>
            <p className="text-13 whitespace-pre-line text-fg">{p.text}</p>
          </li>
        ))}
      </ol>
      {cursor ? (
        <div>
          <Button
            size="sm"
            disabled={pending}
            onClick={() =>
              startTransition(async () => {
                const res = await loadPassages(documentId, cursor);
                if (!res.ok) {
                  setError(res.error);
                  return;
                }
                setError(null);
                setRows((prev) => [...prev, ...res.data.passages]);
                setCursor(res.data.next_cursor);
              })
            }
          >
            {pending ? <Spinner /> : null}
            Load more passages
          </Button>
        </div>
      ) : null}
      <p role="alert" className="text-sm text-danger empty:hidden">
        {error}
      </p>
    </div>
  );
}
