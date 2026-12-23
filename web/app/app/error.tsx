"use client";

import Link from "next/link";
import { useEffect } from "react";

import { Button } from "@/components/ui/button";

/**
 * An error thrown while rendering an /app page. It renders inside the shell
 * (app/app/layout.tsx), so the sidebar, the header and the way to other pages
 * stay; only the page body is replaced (audit CUX-25).
 */
export default function AppError({ error, reset }: { error: Error & { digest?: string }; reset: () => void }) {
  useEffect(() => {
    console.error(error);
  }, [error]);

  return (
    <div role="alert" className="flex max-w-xl flex-col gap-4 py-10">
      <h1 className="text-xl leading-[1.15] font-normal tracking-[-0.035em] text-fg">This page hit an error</h1>
      <p className="text-sm text-muted">
        Something failed while loading it. Trying again usually works. The rest of the workspace is unaffected.
      </p>
      {error.digest ? (
        <p className="text-xs text-muted">
          Reference <code className="font-mono text-fg">{error.digest}</code>
        </p>
      ) : null}
      <div className="flex flex-wrap items-center gap-3">
        <Button type="button" variant="primary" onClick={reset}>
          Try again
        </Button>
        <Button asChild variant="ghost">
          <Link href="/app">Go to Overview</Link>
        </Button>
      </div>
    </div>
  );
}
