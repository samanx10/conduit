"use client";

import { useRouter } from "next/navigation";
import { useState } from "react";

import { Button } from "@/components/ui/button";

/**
 * Delete asks first, like revoking an agent: the document's text, passages and
 * embeddings go at once, and it can't be undone. The request goes to
 * /api/documents/[id], which forwards it to the gateway with the session's token.
 */
export function DeleteDocumentButton({
  documentId,
  title,
  afterDelete,
}: {
  documentId: string;
  title: string;
  /** Where to go once it is gone (the detail page leaves for the list). */
  afterDelete?: string;
}) {
  const router = useRouter();
  const [confirming, setConfirming] = useState(false);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function remove() {
    setPending(true);
    setError(null);
    try {
      const res = await fetch(`/api/documents/${encodeURIComponent(documentId)}`, { method: "DELETE" });
      if (!res.ok && res.status !== 404) {
        const body = (await res.json().catch(() => null)) as { detail?: string } | null;
        setError(body?.detail ?? `Delete failed (${res.status}).`);
        return;
      }
      // 404: already gone (another tab, another member). Refresh either way.
      setConfirming(false);
      if (afterDelete) router.push(afterDelete);
      else router.refresh();
    } catch {
      setError("Delete failed: the app could not be reached.");
    } finally {
      setPending(false);
    }
  }

  return (
    <div className="flex flex-wrap items-center justify-end gap-2">
      {confirming ? (
        <>
          <span className="text-13 text-fg">
            Delete {title}? Its passages leave search and answers now. This can&apos;t be undone.
          </span>
          <Button type="button" variant="danger" size="sm" disabled={pending} onClick={() => void remove()}>
            {pending ? "Deleting…" : "Delete"}
          </Button>
          <Button type="button" size="sm" disabled={pending} onClick={() => setConfirming(false)}>
            Keep
          </Button>
        </>
      ) : (
        <Button type="button" variant="ghost" size="sm" aria-label={`Delete ${title}`} onClick={() => setConfirming(true)}>
          Delete
        </Button>
      )}
      <p role="alert" className="w-full text-right text-xs text-danger empty:hidden">
        {error}
      </p>
    </div>
  );
}
