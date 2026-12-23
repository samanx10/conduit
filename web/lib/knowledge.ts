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
  /** The embedding space the query ran in (ADR-009); absent on older gateways. */
  space?: string;
  /** True when the query couldn't be embedded and the search ran keyword-only. */
  degraded?: boolean;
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
  /** On a refusal: "gate" means no model was called; "model" means passages were sent and the model declined or cited none. */
  refused_by?: "gate" | "model";
  reason?: "no_evidence" | "model_declined" | "no_valid_citation";
  /** The embedding space the evidence came from, and whether its vector channel was down. */
  space?: string;
  degraded?: boolean;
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

// Mirrors gateway/internal/answer: `[1]`, a list `[1, 2]` and a range `[1-3]` (hyphen or en dash).
const MARKER = /\[(\d{1,2}(?:\s*[,\u2013-]\s*\d{1,2})*)\]/g;

/** Expand one marker's inside ("1, 3-4") to numbers. Ranges stop at `max`; a backwards range is nothing. */
export function markerNumbers(inner: string, max: number): number[] {
  const out: number[] = [];
  for (const raw of inner.split(",")) {
    const [lo, hi] = raw.replace("\u2013", "-").split("-").map((s) => Number(s.trim()));
    if (hi === undefined) {
      out.push(lo);
      continue;
    }
    for (let n = lo; n <= Math.min(hi, max); n++) out.push(n);
  }
  return out;
}

/**
 * Split an answer into text and citation numbers, for rendering markers as links.
 * `max` is the highest passage number, which caps a range like `[1-99]`.
 */
export function splitCitations(answer: string, max = 99): Array<string | number> {
  const parts: Array<string | number> = [];
  const re = new RegExp(MARKER);
  let last = 0;
  for (let m = re.exec(answer); m; m = re.exec(answer)) {
    if (m.index > last) parts.push(answer.slice(last, m.index));
    parts.push(...markerNumbers(m[1], max));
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
