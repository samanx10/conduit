"use client";

import Link from "next/link";

import { tabListStyles, tabTriggerStyles } from "@/components/ui/tabs";

/** Documents | Deleted, as links: the view is in the URL (?view=deleted). */
export function DocumentsTabs({ view }: { view: "documents" | "deleted" }) {
  return (
    <nav aria-label="Document views" className={tabListStyles()}>
      <Link href="/app/documents" aria-current={view === "documents" ? "page" : undefined} className={tabTriggerStyles()}>
        Documents
      </Link>
      <Link
        href="/app/documents?view=deleted"
        aria-current={view === "deleted" ? "page" : undefined}
        className={tabTriggerStyles()}
      >
        Deleted
      </Link>
    </nav>
  );
}
