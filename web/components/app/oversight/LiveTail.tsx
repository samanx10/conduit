"use client";

import { useRouter } from "next/navigation";
import { useEffect, useState } from "react";

import { Button } from "@/components/ui/button";

const EVERY_MS = 5000;

/**
 * "Live": while on, asks every 5 s whether rows newer than the newest one on
 * screen match the filters, and re-renders the list when they do. Off by
 * default and off in background tabs. Only on the first page: an older page
 * stays still.
 */
export function LiveTail({ newestId, query }: { newestId: number; query: string }) {
  const router = useRouter();
  const [on, setOn] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!on) return;
    let stopped = false;
    const poll = async () => {
      if (document.visibilityState === "hidden") return;
      const sep = query ? "&" : "?";
      try {
        const res = await fetch(`/api/audit${query}${sep}after=${newestId}`, { cache: "no-store" });
        if (stopped) return;
        if (!res.ok) {
          setError("Live updates paused: the gateway did not answer.");
          return;
        }
        setError(null);
        const body = (await res.json()) as { events: unknown[] };
        if (body.events.length > 0) router.refresh();
      } catch {
        if (!stopped) setError("Live updates paused: offline.");
      }
    };
    const timer = window.setInterval(() => void poll(), EVERY_MS);
    const onVisible = () => {
      if (document.visibilityState === "visible") void poll();
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      stopped = true;
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [on, query, router, newestId]);

  return (
    <span className="inline-flex items-center gap-2">
      <Button type="button" size="sm" variant={on ? "primary" : "secondary"} aria-pressed={on} onClick={() => setOn((v) => !v)}>
        <span aria-hidden="true" className={on ? "size-1.5 animate-[pulse_1.2s_ease-in-out_infinite] rounded-full bg-accent" : "size-1.5 rounded-full border border-faint"} />
        Live
      </Button>
      <span role="status" className="text-xs text-muted">
        {error ?? (on ? "New rows appear as they arrive." : "")}
      </span>
    </span>
  );
}
