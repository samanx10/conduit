// The status vocabularies the app shows. One place, so the gateway's error codes
// (CLAUDE.md "Contracts") and the UI's labels can't drift apart.

/** Outcome of one tool call through the eight-stage pipeline. */
export const DECISIONS = [
  "ALLOWED",
  "DENIED",
  "PENDING_APPROVAL",
  "APPROVED",
  "REJECTED",
  "RATE_LIMITED",
  "INVALID_ARGS",
] as const;
export type Decision = (typeof DECISIONS)[number];

/**
 * What a held call's lifecycle adds to the audit log (00130): nobody decided
 * in time, the agent took it back, or the run's outcome is unknown (ERROR at
 * stage execute, error EXECUTION_UNKNOWN).
 */
export const LIFECYCLE_DECISIONS = ["EXPIRED", "WITHDRAWN", "ERROR"] as const;
export type LifecycleDecision = (typeof LIFECYCLE_DECISIONS)[number];

/** `documents.status` (db/migrations/00001_core.sql). */
export type DocumentStatus = "pending" | "ingesting" | "ready" | "failed";

/** `ingest_jobs.status`. */
export type IngestJobStatus = "queued" | "running" | "done" | "failed";

export function isDecision(value: string): value is Decision {
  return (DECISIONS as readonly string[]).includes(value);
}

export function isLifecycleDecision(value: string): value is LifecycleDecision {
  return (LIFECYCLE_DECISIONS as readonly string[]).includes(value);
}
