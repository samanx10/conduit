import "server-only";

import { type ApiResult, apiGet } from "@/lib/api";
import type {
  DeletionPage,
  DocumentDetail,
  DocumentPage,
  DocumentQuery,
  PassagePage,
  SampleLoad,
} from "@/lib/document-format";

export type { DocumentRow } from "@/lib/document-format";

/** `GET /v1/documents` with the listing's filters and cursor. */
export function listDocuments(query: DocumentQuery = {}): Promise<ApiResult<DocumentPage>> {
  return apiGet<DocumentPage>(`/v1/documents${documentsSearch(query)}`);
}

export function documentsSearch(query: DocumentQuery): string {
  const params = new URLSearchParams();
  if (query.status) params.set("status", query.status);
  if (query.q?.trim()) params.set("q", query.q.trim());
  if (query.cursor) params.set("cursor", query.cursor);
  if (query.limit) params.set("limit", String(query.limit));
  const s = params.toString();
  return s ? `?${s}` : "";
}

export function getDocument(id: string): Promise<ApiResult<DocumentDetail>> {
  return apiGet<DocumentDetail>(`/v1/documents/${encodeURIComponent(id)}`);
}

export function listPassages(id: string, after?: string): Promise<ApiResult<PassagePage>> {
  const q = after ? `?limit=50&after=${encodeURIComponent(after)}` : "?limit=50";
  return apiGet<PassagePage>(`/v1/documents/${encodeURIComponent(id)}/passages${q}`);
}

export function listDeletions(before?: number): Promise<ApiResult<DeletionPage>> {
  return apiGet<DeletionPage>(`/v1/documents/deletions${before ? `?before=${before}` : ""}`);
}

export function getSampleStatus(): Promise<ApiResult<SampleLoad>> {
  return apiGet<SampleLoad>("/v1/workspace/sample");
}

/** The caller's teams, from the token the gateway verifies (`GET /me`). */
export async function myTeams(): Promise<string[]> {
  const res = await apiGet<{ groups?: unknown }>("/me");
  if (!res.ok || !Array.isArray(res.data.groups)) return [];
  return res.data.groups.filter((g): g is string => typeof g === "string");
}

/** A UUID as the gateway issues them; anything else is a 404 without a round trip. */
export function isDocumentId(id: string): boolean {
  return /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(id);
}
