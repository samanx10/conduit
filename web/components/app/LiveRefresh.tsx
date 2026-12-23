"use client";

import { useRouter } from "next/navigation";
import { useEffect } from "react";

/**
 * Re-renders the page's server components every `everyMs` while `active`, and
 * only while the tab is visible: a background tab costs the gateway nothing.
 * Coming back to the tab refreshes at once.
 */
export function LiveRefresh({ active, everyMs = 5000 }: { active: boolean; everyMs?: number }) {
  const router = useRouter();
  useEffect(() => {
    if (!active) return;
    let id: number | undefined;
    const start = () => {
      window.clearInterval(id);
      id = window.setInterval(() => router.refresh(), everyMs);
    };
    const onVisibility = () => {
      if (document.visibilityState === "visible") {
        router.refresh();
        start();
      } else {
        window.clearInterval(id);
      }
    };
    if (document.visibilityState === "visible") start();
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      window.clearInterval(id);
      document.removeEventListener("visibilitychange", onVisibility);
    };
  }, [active, everyMs, router]);
  return null;
}
