import "server-only";

import { type ApiResult, apiGet } from "@/lib/api";
import type { DocumentStatus, IngestJobStatus } from "@/lib/decisions";

/** One row of `GET /v1/documents` (gateway/internal/store/documents.go). */
export type DocumentRow = {
  id: string;
  title: string;
  status: DocumentStatus;
  page_count: number | null;
  chunks: number;
  quality: { warnings?: string[] } | null;
  error: string | null;
  /** The latest ingest job; `job_error` is the worker's reason when it failed. */
  job_status: IngestJobStatus | null;
  job_error: string | null;
};

export function listDocuments(): Promise<ApiResult<{ documents: DocumentRow[] }>> {
  return apiGet<{ documents: DocumentRow[] }>("/v1/documents");
}
