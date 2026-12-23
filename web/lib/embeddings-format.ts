/**
 * Settings → Search embeddings (Phase 8 W5, ADR-009): the gateway's
 * GET/PUT /v1/settings/embeddings shapes and the pure helpers the section and
 * its tests use. No imports, so `node --test` runs it as is.
 */

export type EmbeddingProvider = "hashing" | "local" | "openai" | "gemini";

export type SpaceInfo = {
  id: number;
  name: string;
  provider: EmbeddingProvider;
  model: string;
  /** Document text and queries leave the deployment (a workspace's own provider). */
  external: boolean;
  available: boolean;
  reason?: string;
  min_score: number;
  min_coverage: number;
};

export type ReembedProgress = {
  total: number;
  done: number;
  running: number;
  queued: number;
  failed: number;
  last_error: string | null;
};

export type EmbeddingKey = {
  configured: boolean;
  provider?: "openai" | "gemini";
  model?: string;
  base_url?: string;
  send_dimensions: boolean;
  last4?: string;
  updated_at?: string;
};

export type EmbeddingsStatus = {
  active: SpaceInfo;
  next: SpaceInfo | null;
  reembed: ReembedProgress | null;
  spaces: SpaceInfo[];
  key: EmbeddingKey;
  keys_enabled: boolean;
  byok_allowed: boolean;
  local_configured: boolean;
  degraded_searches: number;
};

type SpaceCopy = { label: string; hint: string };

const SPACE_COPY: Record<string, SpaceCopy> = {
  "hashing-v1": {
    label: "Hashing",
    hint: "Matches words, not meaning. Runs inside the gateway with nothing else to set up.",
  },
  "leaf-ir-768": {
    label: "Local model",
    hint: "A small search model (leaf-ir) running next to the gateway. Finds passages by meaning; nothing leaves this deployment.",
  },
  "openai-768": {
    label: "OpenAI-compatible, your key",
    hint: "text-embedding-3-small or any OpenAI-compatible endpoint, with this workspace's key.",
  },
  "gemini-768": {
    label: "Gemini, your key",
    hint: "gemini-embedding-001 with this workspace's Google AI Studio key.",
  },
};

const PROVIDER_COPY: Record<EmbeddingProvider, string> = {
  hashing: "Hashing",
  local: "Local model",
  openai: "OpenAI-compatible",
  gemini: "Gemini",
};

/** A short name for a space, for the badge and the list. Unknown spaces show their name. */
export function spaceLabel(name: string): string {
  return SPACE_COPY[name]?.label ?? name;
}

export function spaceHint(space: Pick<SpaceInfo, "name" | "provider">): string {
  return SPACE_COPY[space.name]?.hint ?? `${PROVIDER_COPY[space.provider] ?? space.provider} embeddings.`;
}

/** The BYOK provider a space needs a key for, or null when it needs none. */
export function keyProviderFor(space: Pick<SpaceInfo, "provider">): "openai" | "gemini" | null {
  return space.provider === "openai" || space.provider === "gemini" ? space.provider : null;
}

/**
 * Whether choosing `space` needs a key typed into the form: it uses a
 * provider key and the stored one is missing or for the other provider.
 */
export function needsKeyInput(space: Pick<SpaceInfo, "provider">, key: EmbeddingKey): boolean {
  const provider = keyProviderFor(space);
  return provider !== null && !(key.configured && key.provider === provider);
}

/** "8 of 12 documents re-embedded" (+ running/failed), for the progress line. */
export function progressLine(p: ReembedProgress): string {
  const parts = [`${p.done} of ${p.total} ${p.total === 1 ? "document" : "documents"} re-embedded`];
  if (p.running > 0) parts.push(`${p.running} in progress`);
  if (p.failed > 0) parts.push(`${p.failed} failed`);
  return parts.join(", ");
}

/** 0..1, for the meter. An empty re-embed is complete. */
export function progressRatio(p: ReembedProgress): number {
  if (p.total <= 0) return 1;
  return Math.min(1, Math.max(0, p.done / p.total));
}

/** True while jobs are still queued or running: the page keeps refreshing. */
export function reembedActive(p: ReembedProgress | null): boolean {
  return p !== null && p.queued + p.running > 0;
}

/** "Answers need a passage scoring 0.47, or one covering 70% of the question's words." */
export function gateLine(space: Pick<SpaceInfo, "min_score" | "min_coverage">): string {
  const cover = space.min_coverage > 1 ? "" : `, or one containing ${Math.round(space.min_coverage * 100)}% of the question's words`;
  return `Ask answers only with a passage scoring at least ${space.min_score.toFixed(2)}${cover}.`;
}

export type EmbeddingsChange = {
  space: string;
  confirm_external: boolean;
  key?: { provider: "openai" | "gemini"; api_key: string; model: string; base_url: string };
};

export type Parsed<T> = { ok: true; value: T } | { ok: false; error: string };

/**
 * Reads the switch form. The gateway re-validates everything; this gives the
 * clear message first and never sends a key field for a space that has none.
 */
export function parseEmbeddingsForm(
  get: (name: string) => string | null,
  spaces: Pick<SpaceInfo, "name" | "provider" | "external">[],
  key: EmbeddingKey,
): Parsed<EmbeddingsChange> {
  const name = (get("space") ?? "").trim();
  const space = spaces.find((s) => s.name === name);
  if (!space) return { ok: false, error: "Pick an embedding option." };
  const confirm = get("confirm_external") === "on";
  if (space.external && !confirm) {
    return { ok: false, error: "Tick the box to confirm that document text may be sent to the provider." };
  }
  const change: EmbeddingsChange = { space: space.name, confirm_external: space.external && confirm };
  const provider = keyProviderFor(space);
  const apiKey = (get("api_key") ?? "").trim();
  if (provider === null) return { ok: true, value: change };
  if (!apiKey) {
    if (needsKeyInput(space, key)) return { ok: false, error: "Paste an API key for this provider." };
    return { ok: true, value: change };
  }
  if (apiKey.length < 8 || apiKey.length > 512 || /\s/.test(apiKey)) {
    return { ok: false, error: "That doesn't look like an API key: 8 to 512 characters, no spaces." };
  }
  const baseURL = provider === "openai" ? (get("base_url") ?? "").trim() : "";
  if (baseURL && !/^https?:\/\/[^\s]+$/i.test(baseURL)) {
    return { ok: false, error: "The base URL must start with https://." };
  }
  change.key = { provider, api_key: apiKey, model: (get("model") ?? "").trim(), base_url: baseURL };
  return { ok: true, value: change };
}

/** What the confirmation line says a switch will do. */
export function switchSummary(status: Pick<EmbeddingsStatus, "active" | "next">, target: string): string {
  if (target === status.active.name) {
    return status.next ? `Stops moving to ${spaceLabel(status.next.name)}; search stays on ${spaceLabel(target)}.` : "Already in use.";
  }
  if (status.next && target === status.next.name) return "Retries the documents that failed.";
  return `Re-embeds every document. Search keeps using ${spaceLabel(status.active.name)} until all of them are done.`;
}
