// Shapes of the gateway's knowledge routes (gateway/internal/retrieval,
// gateway/internal/answer). Types only, so client components can import them.

import type { Provider } from "@/lib/providers";

export type Hit = {
  chunk_id: string;
  document_id: string;
  title: string;
  text: string;
  page: number | null;
  section: string | null;
  score: number;
  vector_score?: number;
};

export type RankedHit = Hit & { rank: number };

/** `POST /v1/search/debug`: one query ranked every way at once. */
export type SearchDebug = {
  query: string;
  keyword_query: string;
  rrf_k: number;
  vector: RankedHit[];
  keyword: RankedHit[];
  fused: RankedHit[];
  reranked: RankedHit[] | null;
  reranker: string;
};

export type Citation = {
  n: number;
  chunk_id: string;
  document_id: string;
  title: string;
  section: string | null;
  page: number | null;
  text: string;
};

/** `POST /v1/answer`. `model` is "fake" unless the workspace stored a provider key. */
export type Answer = {
  answer: string;
  citations: Citation[];
  model: string;
  refused: boolean;
};

export type { Provider };

/** `GET /v1/settings/model-key`. The key itself is never returned, only its last 4. */
export type ModelKey = {
  configured: boolean;
  enabled: boolean;
  provider?: Provider;
  model?: string;
  base_url?: string | null;
  last4?: string;
  updated_at?: string;
};

export type Result<T> = { ok: true; data: T } | { ok: false; error: string };

/** Split an answer into text and `[n]` citation markers, for rendering markers as links. */
export function splitCitations(answer: string): Array<string | number> {
  const parts: Array<string | number> = [];
  const re = /\[(\d{1,2})\]/g;
  let last = 0;
  for (let m = re.exec(answer); m; m = re.exec(answer)) {
    if (m.index > last) parts.push(answer.slice(last, m.index));
    parts.push(Number(m[1]));
    last = m.index + m[0].length;
  }
  if (last < answer.length) parts.push(answer.slice(last));
  return parts;
}

/** Where a chunk sits in each list (1-based), or null when the list doesn't have it. */
export function ranksOf(debug: SearchDebug, chunkId: string) {
  const find = (list: RankedHit[] | null) => list?.find((h) => h.chunk_id === chunkId)?.rank ?? null;
  return {
    vector: find(debug.vector),
    keyword: find(debug.keyword),
    fused: find(debug.fused),
    reranked: find(debug.reranked),
  };
}
