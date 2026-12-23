"use client";

import { useSyncExternalStore } from "react";

import type { PendingCount } from "@/lib/approvals-format";

/**
 * One poller for the pending count, however many components read it (the
 * sidebar badge, the inbox's "new held calls" pill). It asks every 15 s while
 * the tab is visible, at once when the tab comes back, and when a decision on
 * this page fires `conduit:approvals-changed`. Hidden tabs don't poll.
 */

export const POLL_MS = 15_000;
const CHANGED = "conduit:approvals-changed";

let current: PendingCount | null = null;
let timer: number | undefined;
let inFlight: AbortController | null = null;
const listeners = new Set<() => void>();

async function load() {
  if (typeof document !== "undefined" && document.visibilityState === "hidden") return;
  inFlight?.abort();
  const controller = new AbortController();
  inFlight = controller;
  try {
    const res = await fetch("/api/approvals/count", { cache: "no-store", signal: controller.signal });
    if (!res.ok) return;
    const next = (await res.json()) as PendingCount;
    if (
      !current ||
      current.pending_count !== next.pending_count ||
      current.newest_call_id !== next.newest_call_id ||
      current.next_expires_at !== next.next_expires_at
    ) {
      current = next;
      for (const l of listeners) l();
    }
  } catch {
    // Offline or aborted: keep the last count.
  } finally {
    if (inFlight === controller) inFlight = null;
  }
}

function onVisible() {
  if (document.visibilityState === "visible") void load();
}

function start() {
  void load();
  timer = window.setInterval(() => void load(), POLL_MS);
  document.addEventListener("visibilitychange", onVisible);
  window.addEventListener(CHANGED, onVisible);
}

function stop() {
  window.clearInterval(timer);
  timer = undefined;
  inFlight?.abort();
  document.removeEventListener("visibilitychange", onVisible);
  window.removeEventListener(CHANGED, onVisible);
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  if (listeners.size === 1) start();
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0) stop();
  };
}

/** The latest pending count, or null before the first answer. */
export function usePendingCount(): PendingCount | null {
  return useSyncExternalStore(
    subscribe,
    () => current,
    () => null,
  );
}

/** Ask for a fresh count now (after a decision on this page). */
export function announceApprovalsChanged() {
  if (typeof window !== "undefined") window.dispatchEvent(new Event(CHANGED));
}
