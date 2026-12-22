"use server";

import { revalidatePath } from "next/cache";

import { apiDelete, apiGet, apiPost, apiPut } from "@/lib/api";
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
