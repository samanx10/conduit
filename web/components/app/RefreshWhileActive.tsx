"use client";

import { useRouter } from "next/navigation";
import { useEffect } from "react";

export function RefreshWhileActive({ active, path }: { active: boolean; path: string }) {
  const router = useRouter();
  useEffect(() => {
    if (!active) return;
    let poll: number | undefined;
    let refresh: number | undefined;
    const fallback = () => {
      poll ??= window.setInterval(() => router.refresh(), 1000);
    };
    const stopPolling = () => {
      window.clearInterval(poll);
      poll = undefined;
    };
    if (typeof EventSource === "undefined") {
      fallback();
      return stopPolling;
    }

    const source = new EventSource(path);
    const timeout = window.setTimeout(fallback, 3000);
    const cleanup = () => {
      source.close();
      stopPolling();
      window.clearTimeout(timeout);
      window.clearTimeout(refresh);
    };
    source.addEventListener("progress", () => {
      window.clearTimeout(timeout);
      stopPolling();
      // One server render can cover a burst of committed span updates.
      refresh ??= window.setTimeout(() => {
        refresh = undefined;
        router.refresh();
      }, 150);
    });
    source.addEventListener("done", () => {
      cleanup();
      router.refresh();
    });
    source.onerror = fallback;
    return cleanup;
  }, [active, path, router]);
  return null;
}
