import "server-only";

import { type ApiResult, apiGet } from "@/lib/api";
import type { DocumentStatus } from "@/lib/decisions";

/** One row of `GET /v1/documents` (gateway/internal/store/documents.go). */
export type DocumentRow = {
  id: string;
  title: string;
  status: DocumentStatus;
  page_count: number | null;
  chunks: number;
  quality: { warnings?: string[] } | null;
  error: string | null;
};

export function listDocuments(): Promise<ApiResult<{ documents: DocumentRow[] }>> {
  return apiGet<{ documents: DocumentRow[] }>("/v1/documents");
}
