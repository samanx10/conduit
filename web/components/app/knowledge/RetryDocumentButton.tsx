"use client";

import { RotateCw } from "lucide-react";
import { useRouter } from "next/navigation";
import { useState, useTransition } from "react";

import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/spinner";
import { reingestDocument } from "@/lib/knowledge-actions";

/**
 * Queue a fresh ingest job for one document: "Retry" on a failed row,
 * "Re-ingest" on the detail page. The attempts start again from zero and the
 * failed job stays in the document's history.
 */
export function RetryDocumentButton({
  documentId,
  title,
  label = "Retry",
}: {
  documentId: string;
  title: string;
  label?: string;
}) {
  const router = useRouter();
  const [error, setError] = useState<string | null>(null);
  const [pending, startTransition] = useTransition();
  return (
    <span className="inline-flex flex-col items-end gap-1">
      <Button
        type="button"
        size="sm"
        variant="ghost"
        disabled={pending}
        aria-label={`${label} ${title}`}
        onClick={() =>
          startTransition(async () => {
            const res = await reingestDocument(documentId);
            setError(res.ok ? null : res.error);
            if (res.ok) router.refresh();
          })
        }
      >
        {pending ? <Spinner /> : <RotateCw />}
        {label}
      </Button>
      <span role="alert" className="text-xs text-danger empty:hidden">
        {error}
      </span>
    </span>
  );
}
