"use client";

import { useRouter } from "next/navigation";
import { useEffect, useRef } from "react";

import { usePendingCount } from "@/components/app/oversight/pending-store";
import { badgeLabel, titleWithCount } from "@/lib/approvals-format";

/**
 * The live pending count for the Approvals nav link (`trailing`), kept fresh
 * by the shared poller. It also puts the count in the tab title, and when the
 * person turned on browser alerts (on the Approvals page) and the tab is in
 * the background, a new held call raises one notification.
 */
export function PendingBadge() {
  const router = useRouter();
  const count = usePendingCount();
  const pending = count?.pending_count ?? 0;
  const seenNewest = useRef<string | null | undefined>(undefined);

  useEffect(() => {
    const apply = () => {
      const next = titleWithCount(document.title, pending);
      if (next !== document.title) document.title = next;
    };
    apply();
    // Next.js sets the title on every navigation; put the count back after it.
    const observer = new MutationObserver(apply);
    observer.observe(document.head, { subtree: true, childList: true, characterData: true });
    return () => {
      observer.disconnect();
      document.title = titleWithCount(document.title, 0);
    };
  }, [pending]);

  useEffect(() => {
    if (!count) return;
    const newest = count.newest_call_id;
    // The first answer only sets the baseline: nothing is "new" on page load.
    if (seenNewest.current === undefined) {
      seenNewest.current = newest;
      return;
    }
    if (!newest || newest === seenNewest.current) return;
    seenNewest.current = newest;
    if (typeof Notification === "undefined" || Notification.permission !== "granted") return;
    if (document.visibilityState === "visible") return;
    const n = new Notification("Approval needed in Conduit", {
      body: `${count.pending_count} ${count.pending_count === 1 ? "call is" : "calls are"} waiting for a decision.`,
      tag: "conduit-approvals",
    });
    n.onclick = () => {
      window.focus();
      router.push(`/app/approvals?call=${encodeURIComponent(newest)}`);
    };
  }, [count, router]);

  const label = badgeLabel(pending);
  if (!label) return null;
  return (
    <span className="ml-auto rounded-xs bg-accent-soft px-1.5 font-mono text-2xs text-accent tabular-nums">
      {label}
      <span className="sr-only"> {pending === 1 ? "call waiting" : "calls waiting"}</span>
    </span>
  );
}
