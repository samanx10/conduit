"use client";

import { Download } from "lucide-react";

import { DemoLock } from "@/components/app/DemoLock";
import { buttonVariants } from "@/components/ui/button";
import { cn } from "@/lib/utils";

/**
 * Download what the filters show, newest first: CSV for a spreadsheet,
 * NDJSON for a pipeline. Up to 100,000 rows: a larger range is cut there, so
 * narrow the time range to get the rest. Needs the member role.
 */
export function ExportLinks({ csv, ndjson }: { csv: string; ndjson: string }) {
  return (
    <DemoLock min="member">
      {(locked) => (
        <span className="inline-flex items-center gap-1">
          {[
            { href: csv, label: "CSV" },
            { href: ndjson, label: "NDJSON" },
          ].map(({ href, label }) =>
            locked ? (
              <span key={label} aria-disabled="true" className={cn(buttonVariants({ variant: "ghost", size: "sm" }), "opacity-50")}>
                <Download />
                {label}
              </span>
            ) : (
              <a key={label} href={href} download className={buttonVariants({ variant: "ghost", size: "sm" })}>
                <Download />
                Export {label}
              </a>
            ),
          )}
        </span>
      )}
    </DemoLock>
  );
}
