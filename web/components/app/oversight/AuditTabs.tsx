"use client";

import Link from "next/link";

import { tabListStyles, tabTriggerStyles } from "@/components/ui/tabs";

/**
 * URL tabs for the Audit page: tool calls and admin changes. A client
 * component because the tab styles live in the (client) tabs module.
 */
export function AuditTabs({ view }: { view: "calls" | "admin" }) {
  return (
    <nav aria-label="Audit views" className={tabListStyles()}>
      <Link href="/app/audit" aria-current={view === "calls" ? "page" : undefined} className={tabTriggerStyles()}>
        Tool calls
      </Link>
      <Link href="/app/audit?view=admin" aria-current={view === "admin" ? "page" : undefined} className={tabTriggerStyles()}>
        Admin changes
      </Link>
    </nav>
  );
}
