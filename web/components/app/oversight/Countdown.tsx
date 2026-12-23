"use client";

import { useEffect, useState } from "react";

import { countdown } from "@/lib/approvals-format";
import { formatTimestamp } from "@/lib/format";
import { cn } from "@/lib/utils";

/**
 * Time left before a held call expires, on this browser's clock. It ticks once
 * a second in the last ten minutes and once a minute before that. Screen
 * readers get the label on focus, not every tick.
 */
export function Countdown({ expiresAt, initial }: { expiresAt: string; initial: string }) {
  const [state, setState] = useState<ReturnType<typeof countdown> | null>(null);

  useEffect(() => {
    let timer: number | undefined;
    const tick = () => {
      const next = countdown(expiresAt);
      setState(next);
      if (!next.expired) timer = window.setTimeout(tick, Math.max(250, next.nextTickMs));
    };
    tick();
    return () => window.clearTimeout(timer);
  }, [expiresAt]);

  return (
    <time
      dateTime={expiresAt}
      title={formatTimestamp(expiresAt)}
      className={cn("tabular-nums", state?.urgent && "text-accent", state?.expired && "font-medium")}
    >
      {state ? (state.expired ? "Expired: it can no longer be approved" : state.label) : initial}
    </time>
  );
}
