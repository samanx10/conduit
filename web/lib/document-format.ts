// Shapes of the gateway's document routes (gateway/internal/store/documents.go,
// sample.go, deletions.go; gateway/internal/server/routes_documents.go) and the
// pure helpers the document pages share. Types and pure functions only, so
// client components and node:test can import them.

import type { DocumentStatus, IngestJobStatus } from "@/lib/decisions";

export type JobKind = "ingest" | "reingest" | "sample_load";

/** One row of `GET /v1/documents`. */
export type DocumentRow = {
  id: string;
  title: string;
  status: DocumentStatus;
  mime: string;
  size_bytes: number;
  /** Team slugs that may read it; empty means everyone in the workspace. */
  acl: string[];
  /** Created by the sample corpus load. */
  sample: boolean;
  created_by: string | null;
  page_count: number | null;
  chunks: number;
  quality: Quality | null;
  error: string | null;
  created_at: string;
  updated_at: string;
  /** The latest ingest job; `job_error` is the worker's reason when it failed. */
  job_status: IngestJobStatus | null;
  job_error: string | null;
  job_kind: JobKind | null;
};

/** The worker's quality report (ingest/ingest/quality.py). */
export type Quality = {
  pages?: number;
  chunks?: number;
  characters?: number;
  empty_pages?: number[];
  short_chunks?: number[];
  near_duplicate_chunks?: number[];
  warnings?: string[];
};

export type Usage = { documents: number; bytes: number; max_documents: number; max_bytes: number };

/** This hour's upload meter for the caller, when uploads are metered. */
export type UploadAllowance = { per_hour: number; remaining: number };

export type DocumentPage = {
  documents: DocumentRow[];
  next_cursor: string | null;
  total: number;
  counts: Record<DocumentStatus, number>;
  usage: Usage;
  uploads: UploadAllowance | null;
  max_upload_bytes: number;
};

export type DocumentQuery = { status?: DocumentStatus | ""; q?: string; cursor?: string; limit?: number };

export type Job = {
  id: number;
  kind: JobKind;
  status: IngestJobStatus;
  attempts: number;
  last_error: string | null;
  requested_by: string | null;
  created_at: string;
  updated_at: string;
};

/** `GET /v1/documents/{id}`. */
export type DocumentDetail = DocumentRow & { content_sha256: string | null; jobs: Job[] };

/** One chunk of `GET /v1/documents/{id}/passages`. */
export type Passage = {
  chunk_id: string;
  document_id: string;
  title: string;
  text: string;
  page: number | null;
  section: string | null;
};

export type PassagePage = { passages: Passage[]; next_cursor: string | null };

/** One row of `GET /v1/documents/deletions`. */
export type Deletion = {
  id: number;
  document_id: string;
  title: string;
  mime: string;
  size_bytes: number;
  chunks: number;
  actor: string;
  actor_name: string;
  deleted_at: string;
};

export type DeletionPage = { deletions: Deletion[]; next_cursor: number | null };

export type SampleStatus = "none" | "queued" | "running" | "done" | "failed";

/** `GET/POST /v1/workspace/sample`. */
export type SampleLoad = {
  status: SampleStatus;
  job_id: number | null;
  error: string | null;
  requested_at: string | null;
  expected: number | null;
  documents: Record<DocumentStatus, number>;
};

/** `POST /v1/settings/model-key/test`. */
export type KeyTest = { ok: boolean; provider: string; model: string; latency_ms: number; error?: string };

export const DOCUMENT_STATUSES: readonly DocumentStatus[] = ["ready", "pending", "ingesting", "failed"];

export const STATUS_LABEL: Record<DocumentStatus, string> = {
  pending: "Pending",
  ingesting: "Ingesting",
  ready: "Ready",
  failed: "Failed",
};

export function isDocumentStatus(value: unknown): value is DocumentStatus {
  return typeof value === "string" && (DOCUMENT_STATUSES as readonly string[]).includes(value);
}

/** `0 bytes`, `812 bytes`, `4.2 KB`, `1.5 MB`, `1 GB`. Binary units, like the gateway's quota copy. */
export function formatBytes(n: number): string {
  if (n < 1024) return `${n} ${n === 1 ? "byte" : "bytes"}`;
  const units = ["KB", "MB", "GB", "TB"];
  let value = n / 1024;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit++;
  }
  return `${value.toFixed(value >= 10 ? 0 : 1).replace(/\.0$/, "")} ${units[unit]}`;
}

/** "Everyone in the workspace" or "hr, security". */
export function aclLabel(acl: readonly string[]): string {
  return acl.length === 0 ? "Everyone" : acl.join(", ");
}

export const JOB_KIND_LABEL: Record<JobKind, string> = {
  ingest: "Ingest",
  reingest: "Re-ingest",
  sample_load: "Sample load",
};

/** A document with an open job can't be queued again until it finishes. */
export function canReingest(doc: Pick<DocumentRow, "job_status">): boolean {
  return doc.job_status !== "queued" && doc.job_status !== "running";
}

/** True while any listed document still has work queued or running. */
export function hasOpenWork(docs: readonly Pick<DocumentRow, "status" | "job_status">[]): boolean {
  return docs.some(
    (d) => d.job_status === "queued" || d.job_status === "running" || d.status === "pending" || d.status === "ingesting",
  );
}

/** The one-line quality summary for a table cell; the detail page shows the rest. */
export function qualitySummary(doc: Pick<DocumentRow, "status" | "error" | "job_error" | "quality">): {
  text: string;
  more: number;
} {
  if (doc.error ?? doc.job_error) return { text: (doc.error ?? doc.job_error) as string, more: 0 };
  const warnings = doc.quality?.warnings ?? [];
  if (warnings.length > 0) return { text: warnings[0], more: warnings.length - 1 };
  return { text: doc.status === "ready" ? "Clean" : "—", more: 0 };
}

export type UsageLine = { label: string; tone: "ok" | "near" | "full" };

/**
 * What the workspace stores against its caps, and the caller's uploads left
 * this hour. `near` from 80%, `full` at the cap, so the page can warn before
 * the 409 does.
 */
export function usageLines(usage: Usage, uploads: UploadAllowance | null): UsageLine[] {
  const tone = (used: number, cap: number): UsageLine["tone"] =>
    cap > 0 && used >= cap ? "full" : cap > 0 && used >= cap * 0.8 ? "near" : "ok";
  const lines: UsageLine[] = [
    {
      label:
        usage.max_documents > 0
          ? `${usage.documents} of ${usage.max_documents} documents`
          : `${usage.documents} ${usage.documents === 1 ? "document" : "documents"}`,
      tone: tone(usage.documents, usage.max_documents),
    },
    {
      label:
        usage.max_bytes > 0
          ? `${formatBytes(usage.bytes)} of ${formatBytes(usage.max_bytes)}`
          : `${formatBytes(usage.bytes)} stored`,
      tone: tone(usage.bytes, usage.max_bytes),
    },
  ];
  if (uploads) {
    lines.push({
      label: `${uploads.remaining} of ${uploads.per_hour} uploads left this hour`,
      tone: uploads.remaining === 0 ? "full" : uploads.remaining <= Math.ceil(uploads.per_hour * 0.2) ? "near" : "ok",
    });
  }
  return lines;
}

export type SampleProgress = {
  /** The load is queued or the worker is still ingesting its documents. */
  working: boolean;
  /** Every sample document has left the queue. */
  finished: boolean;
  ready: number;
  failed: number;
  /** How many documents the load covers, once known. */
  total: number | null;
  message: string;
};

/** What a sample load looks like to a person waiting for it. */
export function sampleProgress(load: SampleLoad | null): SampleProgress {
  const none: SampleProgress = { working: false, finished: false, ready: 0, failed: 0, total: null, message: "" };
  if (!load || load.status === "none") return none;
  const d = load.documents;
  const ready = d.ready ?? 0;
  const failed = d.failed ?? 0;
  const open = (d.pending ?? 0) + (d.ingesting ?? 0);
  const seen = ready + failed + open;
  const total = load.expected ?? (seen > 0 ? seen : null);
  if (load.status === "failed") {
    return { ...none, failed, ready, total, message: load.error ? `The sample load failed: ${load.error}` : "The sample load failed." };
  }
  if (load.status === "queued" || load.status === "running") {
    return { ...none, working: true, ready, failed, total, message: "Waiting for the ingest worker to pick up the sample." };
  }
  const finished = open === 0;
  const of = total ?? seen;
  return {
    working: !finished,
    finished,
    ready,
    failed,
    total,
    message: finished
      ? failed > 0
        ? `${ready} of ${of} sample documents ready, ${failed} failed.`
        : `${ready} sample documents ready.`
      : `${ready} of ${of} sample documents ready…`,
  };
}

/** Questions the acme sample answers, for the Ask and Retrieval starters. */
export const SAMPLE_QUESTIONS = [
  "How long does a customer have to ask for a refund?",
  "What should I check first when the VPN says authentication failed?",
  "How much can I spend on meals while travelling?",
] as const;

/** Team slugs as the gateway accepts them: lowercase letters, digits, - and _. */
const TEAM_SLUG = /^[a-z0-9][a-z0-9_-]{0,62}$/;
export const MAX_DOCUMENT_TEAMS = 20;

export function isTeamSlug(value: string): boolean {
  return TEAM_SLUG.test(value);
}
