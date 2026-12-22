"use client";

import { Upload } from "lucide-react";
import { useRouter } from "next/navigation";
import { useRef, useState } from "react";

import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/spinner";

const ACCEPT = ".pdf,.md,.markdown,.txt";
const MAX_BYTES = 20 * 1024 * 1024;

/**
 * Upload one document. The file goes to /api/documents (which forwards it to the
 * gateway with the session's token); the gateway stores it and queues an ingest
 * job, and the table below picks the new row up on refresh.
 */
export function UploadDocument() {
  const router = useRouter();
  const input = useRef<HTMLInputElement>(null);
  const [pending, setPending] = useState(false);
  const [message, setMessage] = useState<{ tone: "error" | "ok"; text: string } | null>(null);

  async function upload(file: File) {
    setMessage(null);
    if (file.size > MAX_BYTES) {
      setMessage({ tone: "error", text: `${file.name} is larger than 20 MB.` });
      return;
    }
    setPending(true);
    try {
      const form = new FormData();
      form.set("file", file);
      const res = await fetch("/api/documents", { method: "POST", body: form });
      if (!res.ok) {
        const body = (await res.json().catch(() => null)) as { detail?: string } | null;
        setMessage({ tone: "error", text: body?.detail ?? `Upload failed (${res.status}).` });
        return;
      }
      setMessage({ tone: "ok", text: `${file.name} is queued for ingestion.` });
      router.refresh();
    } catch {
      setMessage({ tone: "error", text: "Upload failed: the app could not be reached." });
    } finally {
      setPending(false);
      if (input.current) input.current.value = "";
    }
  }

  return (
    <div className="flex flex-col items-end gap-1.5">
      <input
        ref={input}
        type="file"
        accept={ACCEPT}
        className="sr-only"
        id="document-upload"
        aria-label="Upload document"
        disabled={pending}
        onChange={(e) => {
          const file = e.target.files?.[0];
          if (file) void upload(file);
        }}
      />
      <Button variant="primary" disabled={pending} onClick={() => input.current?.click()}>
        {pending ? <Spinner /> : <Upload />}
        {pending ? "Uploading" : "Upload document"}
      </Button>
      <p className="text-xs text-dim">PDF, Markdown or text, up to 20 MB</p>
      <p
        role={message?.tone === "error" ? "alert" : "status"}
        className={`max-w-xs text-right text-xs empty:hidden ${message?.tone === "error" ? "text-danger" : "text-muted"}`}
      >
        {message?.text}
      </p>
    </div>
  );
}
