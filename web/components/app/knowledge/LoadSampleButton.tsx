"use client";

import { FileStack } from "lucide-react";
import Link from "next/link";
import { useRouter } from "next/navigation";
import { useEffect, useRef, useState, useTransition } from "react";

import { requestSampleLoad, sampleLoadStatus } from "@/app/onboarding/sample-actions";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/spinner";
import { type SampleLoad, sampleProgress } from "@/lib/document-format";
import { cn } from "@/lib/utils";

const POLL_MS = 2000;

/**
 * "Load sample documents": queues the bundled acme corpus for this workspace,
 * then follows the ingest worker's progress until every document has left the
 * queue. With `redirectTo` it goes there once the documents are ready (the
 * onboarding step); without, it refreshes the page it is on.
 *
 * `initial` is the load's status when the page rendered, so a reload mid-way
 * picks the progress up instead of offering the button again.
 */
export function LoadSampleButton({
  initial,
  redirectTo,
  size = "md",
  className,
}: {
  initial: SampleLoad | null;
  redirectTo?: string;
  size?: "sm" | "md" | "lg";
  className?: string;
}) {
  const router = useRouter();
  const [load, setLoad] = useState<SampleLoad | null>(initial);
  const [error, setError] = useState<string | null>(null);
  const [pending, startTransition] = useTransition();
  const progress = sampleProgress(load);
  const finishedRef = useRef(progress.finished);

  // Poll while the worker has work; stop on finish, failure or unmount.
  useEffect(() => {
    if (!progress.working) return;
    let stopped = false;
    const id = window.setInterval(async () => {
      const res = await sampleLoadStatus();
      if (stopped) return;
      if (res.ok) {
        setLoad(res.data);
        setError(null);
      } else {
        setError(res.error);
      }
    }, POLL_MS);
    return () => {
      stopped = true;
      window.clearInterval(id);
    };
  }, [progress.working]);

  // Finished while this page watched: move on.
  useEffect(() => {
    if (!progress.finished || finishedRef.current) return;
    finishedRef.current = true;
    if (redirectTo) router.push(redirectTo);
    else router.refresh();
  }, [progress.finished, redirectTo, router]);

  function start() {
    setError(null);
    startTransition(async () => {
      const res = await requestSampleLoad();
      if (!res.ok) {
        setError(res.error);
        return;
      }
      setLoad(res.data);
    });
  }

  const busy = pending || progress.working;
  const total = progress.total ?? 0;
  const pct = total > 0 ? Math.round(((progress.ready + progress.failed) / total) * 100) : null;

  if (progress.finished && !redirectTo) {
    return (
      <p role="status" className={cn("text-sm text-muted", className)}>
        {progress.message}{" "}
        <Link href="/app/documents" className="text-accent underline-offset-4 hover:underline">
          View documents
        </Link>
      </p>
    );
  }

  return (
    <div className={cn("flex flex-col items-center gap-2", className)}>
      <Button variant="primary" size={size} disabled={busy} onClick={start} aria-describedby="sample-progress">
        {busy ? <Spinner /> : <FileStack />}
        {busy ? "Loading sample documents" : load?.status === "failed" ? "Try again" : "Load sample documents"}
      </Button>
      {busy && pct !== null ? (
        <progress
          max={100}
          value={pct}
          aria-label="Sample documents ready"
          className="h-1 w-48 overflow-hidden rounded-full bg-sunken [&::-moz-progress-bar]:bg-accent [&::-webkit-progress-bar]:bg-sunken [&::-webkit-progress-value]:bg-accent"
        />
      ) : null}
      <p
        id="sample-progress"
        role={error || load?.status === "failed" ? "alert" : "status"}
        className={cn(
          "max-w-sm text-center text-xs empty:hidden",
          error || load?.status === "failed" ? "text-danger" : "text-muted",
        )}
      >
        {error ?? (busy || load?.status === "failed" ? progress.message || "Queuing the sample…" : "")}
      </p>
    </div>
  );
}
