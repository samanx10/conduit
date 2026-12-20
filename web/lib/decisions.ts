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

/** `documents.status` (db/migrations/00001_core.sql). */
export type DocumentStatus = "pending" | "ingesting" | "ready" | "failed";

/** `ingest_jobs.status`. */
export type IngestJobStatus = "queued" | "running" | "done" | "failed";

export function isDecision(value: string): value is Decision {
  return (DECISIONS as readonly string[]).includes(value);
}
