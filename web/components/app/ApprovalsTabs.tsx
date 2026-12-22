"use client";

import Link from "next/link";

import { tabListStyles, tabTriggerStyles } from "@/components/ui/tabs";
import { type ApprovalsView, approvalsHref } from "@/lib/approvals-format";

/** URL tabs for the Approvals page: the pending inbox and the decided history. */
export function ApprovalsTabs({ view, pending }: { view: ApprovalsView; pending: number | null }) {
  return (
    <nav aria-label="Approvals views" className={tabListStyles()}>
      <Link href={approvalsHref("pending")} aria-current={view === "pending" ? "page" : undefined} className={tabTriggerStyles()}>
        Pending
        {pending ? <span className="rounded-xs bg-accent-soft px-1.5 font-mono text-2xs text-accent">{pending}</span> : null}
      </Link>
      <Link href={approvalsHref("history")} aria-current={view === "history" ? "page" : undefined} className={tabTriggerStyles()}>
        Decided
      </Link>
    </nav>
  );
}
