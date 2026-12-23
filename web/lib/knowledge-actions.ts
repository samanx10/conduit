"use server";

import { revalidatePath } from "next/cache";

import { apiDelete, apiGet, apiPatch, apiPost, apiPut } from "@/lib/api";
import {
  type DeletionPage,
  type DocumentPage,
  type DocumentRow,
  isDocumentStatus,
  isTeamSlug,
  type KeyTest,
  MAX_DOCUMENT_TEAMS,
  type PassagePage,
} from "@/lib/document-format";
import { documentsSearch, isDocumentId, listDeletions, listPassages } from "@/lib/documents";
import type { Answer, ModelKey, Result, SearchDebug } from "@/lib/knowledge";
import { isProvider, takesBaseURL } from "@/lib/providers";

// Server actions for the knowledge pages. The browser never holds the gateway
// token: each action mints one from the session (lib/api.ts) and calls the
// gateway itself. Tenant and groups come from that token, never from here.

const MAX_QUERY = 2000;

function clean(value: FormDataEntryValue | null): string {
  return typeof value === "string" ? value.trim() : "";
}

export async function debugSearch(query: string): Promise<Result<SearchDebug>> {
  const q = query.trim();
  if (!q) return { ok: false, error: "Type a query first." };
  if (q.length > MAX_QUERY) return { ok: false, error: "Queries are limited to 2,000 characters." };
  const res = await apiPost<SearchDebug>("/v1/search/debug", { query: q, limit: 10 });
  return res.ok ? res : { ok: false, error: res.error };
}

export async function askQuestion(question: string): Promise<Result<Answer>> {
  const q = question.trim();
  if (!q) return { ok: false, error: "Type a question first." };
  if (q.length > MAX_QUERY) return { ok: false, error: "Questions are limited to 2,000 characters." };
  const res = await apiPost<Answer>("/v1/answer", { question: q });
  return res.ok ? res : { ok: false, error: res.error };
}

export async function getModelKey(): Promise<Result<ModelKey>> {
  const res = await apiGet<ModelKey>("/v1/settings/model-key");
  return res.ok ? res : { ok: false, error: res.error };
}

export type KeyFormState = { error: string | null; saved: boolean };

export async function saveModelKey(_prev: KeyFormState, form: FormData): Promise<KeyFormState> {
  const provider = clean(form.get("provider"));
  const apiKey = clean(form.get("api_key"));
  if (!isProvider(provider)) return { error: "Choose a provider.", saved: false };
  if (apiKey.length < 8) return { error: "Paste the full API key.", saved: false };
  const body = {
    provider,
    api_key: apiKey,
    model: clean(form.get("model")),
    base_url: takesBaseURL(provider) ? clean(form.get("base_url")) : "",
  };
  const res = await apiPut<ModelKey>("/v1/settings/model-key", body);
  if (!res.ok) return { error: res.error, saved: false };
  revalidatePath("/app/settings");
  revalidatePath("/app/ask");
  return { error: null, saved: true };
}

export async function clearModelKey(): Promise<{ error: string | null }> {
  const res = await apiDelete("/v1/settings/model-key");
  if (!res.ok) return { error: res.error };
  revalidatePath("/app/settings");
  revalidatePath("/app/ask");
  return { error: null };
}

/** One click on "Test" (and the automatic run after Save): one tiny answer with the stored key. */
export async function testModelKey(): Promise<Result<KeyTest>> {
  const res = await apiPost<KeyTest>("/v1/settings/model-key/test");
  return res.ok ? res : { ok: false, error: res.error };
}

// ---------------------------------------------------------------- documents

/** The next page of the Documents table, with the same filters. */
export async function loadDocuments(query: { status?: string; q?: string; cursor?: string }): Promise<Result<DocumentPage>> {
  const status = isDocumentStatus(query.status) ? query.status : "";
  const res = await apiGet<DocumentPage>(
    `/v1/documents${documentsSearch({ status, q: (query.q ?? "").slice(0, 200), cursor: query.cursor })}`,
  );
  return res.ok ? res : { ok: false, error: res.error };
}

/** Retry a failed document, or re-ingest a ready one: a fresh job, attempts from zero. */
export async function reingestDocument(id: string): Promise<Result<null>> {
  if (!isDocumentId(id)) return { ok: false, error: "Document not found" };
  const res = await apiPost<unknown>(`/v1/documents/${encodeURIComponent(id)}/reingest`);
  if (!res.ok) return { ok: false, error: res.error };
  revalidatePath("/app/documents");
  revalidatePath(`/app/documents/${id}`);
  return { ok: true, data: null };
}

/** Who can see a document: team slugs, or none for everyone in the workspace. */
export async function setDocumentTeams(id: string, teams: string[]): Promise<Result<DocumentRow>> {
  if (!isDocumentId(id)) return { ok: false, error: "Document not found" };
  const clean = [...new Set(teams.map((t) => t.trim()).filter(Boolean))];
  if (clean.length > MAX_DOCUMENT_TEAMS) return { ok: false, error: `A document can be limited to at most ${MAX_DOCUMENT_TEAMS} teams.` };
  const bad = clean.find((t) => !isTeamSlug(t));
  if (bad) return { ok: false, error: `"${bad.slice(0, 40)}" is not a team.` };
  const res = await apiPatch<DocumentRow>(`/v1/documents/${encodeURIComponent(id)}/acl`, { groups: clean });
  if (!res.ok) return { ok: false, error: res.error };
  revalidatePath("/app/documents");
  revalidatePath(`/app/documents/${id}`);
  return res;
}

export async function loadPassages(id: string, after: string): Promise<Result<PassagePage>> {
  if (!isDocumentId(id)) return { ok: false, error: "Document not found" };
  const res = await listPassages(id, after);
  return res.ok ? res : { ok: false, error: res.error };
}

export async function loadDeletions(before: number): Promise<Result<DeletionPage>> {
  if (!Number.isSafeInteger(before) || before < 1) return { ok: false, error: "Nothing more to load." };
  const res = await listDeletions(before);
  return res.ok ? res : { ok: false, error: res.error };
}
