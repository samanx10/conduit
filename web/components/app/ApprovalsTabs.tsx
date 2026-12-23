"use client";

import Link from "next/link";

import { usePendingCount } from "@/components/app/oversight/pending-store";
import { tabListStyles, tabTriggerStyles } from "@/components/ui/tabs";
import { type ApprovalsView, approvalsHref, badgeLabel } from "@/lib/approvals-format";

/**
 * URL tabs for the Approvals page: the pending inbox, the decided history and
 * the approval rules. The pending count follows the live poller once it has
 * answered, so it matches the sidebar badge.
 */
export function ApprovalsTabs({ view, pending }: { view: ApprovalsView; pending: number | null }) {
  const live = usePendingCount();
  const label = badgeLabel(live?.pending_count ?? pending);
  return (
    <nav aria-label="Approvals views" className={tabListStyles()}>
      <Link href={approvalsHref("pending")} aria-current={view === "pending" ? "page" : undefined} className={tabTriggerStyles()}>
        Pending
        {label ? <span className="rounded-xs bg-accent-soft px-1.5 font-mono text-2xs text-accent tabular-nums">{label}</span> : null}
      </Link>
      <Link href={approvalsHref("history")} aria-current={view === "history" ? "page" : undefined} className={tabTriggerStyles()}>
        Decided
      </Link>
      <Link href={approvalsHref("rules")} aria-current={view === "rules" ? "page" : undefined} className={tabTriggerStyles()}>
        Rules
      </Link>
    </nav>
  );
}
