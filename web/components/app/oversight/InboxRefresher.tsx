"use client";

import { BellRing } from "lucide-react";
import { useRouter } from "next/navigation";
import { useState, useSyncExternalStore, useTransition } from "react";

import { usePendingCount } from "@/components/app/oversight/pending-store";
import { Button } from "@/components/ui/button";
import { newSinceRender } from "@/lib/approvals-format";

/**
 * Watches the inbox without moving it: when held calls arrive after the page
 * was rendered, a pill offers to load them, so a card never jumps while
 * someone reads it. It also offers browser alerts for calls that arrive while
 * the tab is in the background.
 */
export function InboxRefresher({ count, newestId }: { count: number; newestId: string | null }) {
  const live = usePendingCount();
  const router = useRouter();
  const [loading, startLoading] = useTransition();
  const fresh = live ? newSinceRender({ count, newestId }, live) : 0;
  const decidedElsewhere = live !== null && fresh === 0 && live.pending_count < count;

  return (
    <div className="flex min-h-8 flex-wrap items-center justify-between gap-2">
      <div aria-live="polite" className="flex items-center gap-2">
        {fresh > 0 ? (
          <Button
            size="sm"
            variant="secondary"
            className="rounded-full border-accent-line bg-accent-soft text-accent hover:bg-accent-soft"
            disabled={loading}
            onClick={() => startLoading(() => router.refresh())}
          >
            {loading ? "Loading…" : `${fresh} new held ${fresh === 1 ? "call" : "calls"}: show`}
          </Button>
        ) : decidedElsewhere ? (
          <button
            type="button"
            className="text-xs text-muted underline-offset-4 hover:text-fg hover:underline"
            onClick={() => startLoading(() => router.refresh())}
          >
            Some calls were decided or expired elsewhere. Refresh the list
          </button>
        ) : null}
      </div>
      <BrowserAlerts />
    </div>
  );
}

const noSubscription = () => () => {};

function BrowserAlerts() {
  const current = useSyncExternalStore<NotificationPermission | "unsupported" | null>(
    noSubscription,
    () => (typeof Notification === "undefined" ? "unsupported" : Notification.permission),
    () => null,
  );
  const [asked, setPermission] = useState<NotificationPermission | null>(null);
  const permission = asked ?? current;
  if (permission === null || permission === "unsupported") return null;
  if (permission === "granted") {
    return <p className="text-xs text-muted">Browser alerts are on for calls that arrive while this tab is in the background.</p>;
  }
  if (permission === "denied") {
    return <p className="text-xs text-muted">Browser alerts are blocked in this browser&apos;s site settings.</p>;
  }
  return (
    <Button
      size="sm"
      variant="ghost"
      onClick={async () => setPermission(await Notification.requestPermission())}
    >
      <BellRing />
      Turn on browser alerts
    </Button>
  );
}
