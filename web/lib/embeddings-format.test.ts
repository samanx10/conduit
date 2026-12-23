import assert from "node:assert/strict";
import { test } from "node:test";

import {
  type EmbeddingKey,
  gateLine,
  keyProviderFor,
  needsKeyInput,
  parseEmbeddingsForm,
  progressLine,
  progressRatio,
  reembedActive,
  spaceLabel,
  switchSummary,
  type SpaceInfo,
} from "./embeddings-format.ts";

const space = (name: string, provider: SpaceInfo["provider"], over: Partial<SpaceInfo> = {}): SpaceInfo => ({
  id: 0,
  name,
  provider,
  model: name,
  external: provider === "openai" || provider === "gemini",
  available: true,
  min_score: 0.3,
  min_coverage: 0.5,
  ...over,
});

const SPACES = [
  space("hashing-v1", "hashing"),
  space("leaf-ir-768", "local", { id: 1, min_score: 0.47, min_coverage: 0.7 }),
  space("openai-768", "openai", { id: 2 }),
  space("gemini-768", "gemini", { id: 3 }),
];
const NO_KEY: EmbeddingKey = { configured: false, send_dimensions: true };
const OPENAI_KEY: EmbeddingKey = { configured: true, provider: "openai", model: "text-embedding-3-small", send_dimensions: true, last4: "1234" };

const form = (fields: Record<string, string>) => (name: string) => fields[name] ?? null;

test("labels: known spaces get plain names, unknown ones show as stored", () => {
  assert.equal(spaceLabel("leaf-ir-768"), "Local model");
  assert.equal(spaceLabel("hashing-v1"), "Hashing");
  assert.equal(spaceLabel("custom-9"), "custom-9");
});

test("only provider spaces take a key, and only when the stored one doesn't fit", () => {
  assert.equal(keyProviderFor(SPACES[1]), null);
  assert.equal(keyProviderFor(SPACES[3]), "gemini");
  assert.equal(needsKeyInput(SPACES[2], NO_KEY), true);
  assert.equal(needsKeyInput(SPACES[2], OPENAI_KEY), false);
  assert.equal(needsKeyInput(SPACES[3], OPENAI_KEY), true, "a stored OpenAI key doesn't serve Gemini");
  assert.equal(needsKeyInput(SPACES[1], NO_KEY), false);
});

test("progress reads as documents, counts what's left, and stops refreshing when done", () => {
  const p = { total: 12, done: 8, running: 1, queued: 2, failed: 1, last_error: null };
  assert.equal(progressLine(p), "8 of 12 documents re-embedded, 1 in progress, 1 failed");
  assert.equal(progressLine({ ...p, total: 1, done: 0, running: 0, failed: 0 }), "0 of 1 document re-embedded");
  assert.equal(progressRatio(p), 8 / 12);
  assert.equal(progressRatio({ ...p, total: 0, done: 0 }), 1);
  assert.equal(reembedActive(p), true);
  assert.equal(reembedActive({ ...p, queued: 0, running: 0 }), false, "only failures left: nothing to wait for");
  assert.equal(reembedActive(null), false);
});

test("the gate line names both thresholds, and drops coverage when it's off", () => {
  assert.equal(gateLine(SPACES[1]), "Ask answers only with a passage scoring at least 0.47, or one containing 70% of the question's words.");
  assert.equal(gateLine({ min_score: 0.5, min_coverage: 1.01 }), "Ask answers only with a passage scoring at least 0.50.");
});

test("switching to a local space sends only the space", () => {
  const r = parseEmbeddingsForm(form({ space: "leaf-ir-768", api_key: "sk-ignored-123" }), SPACES, NO_KEY);
  assert.deepEqual(r, { ok: true, value: { space: "leaf-ir-768", confirm_external: false } });
});

test("a provider space needs consent and a key, unless the stored key fits", () => {
  assert.equal(parseEmbeddingsForm(form({}), SPACES, NO_KEY).ok, false);
  const noConsent = parseEmbeddingsForm(form({ space: "openai-768", api_key: "sk-test-12345678" }), SPACES, NO_KEY);
  assert.deepEqual(noConsent, { ok: false, error: "Tick the box to confirm that document text may be sent to the provider." });
  const noKey = parseEmbeddingsForm(form({ space: "openai-768", confirm_external: "on" }), SPACES, NO_KEY);
  assert.deepEqual(noKey, { ok: false, error: "Paste an API key for this provider." });
  const stored = parseEmbeddingsForm(form({ space: "openai-768", confirm_external: "on" }), SPACES, OPENAI_KEY);
  assert.deepEqual(stored, { ok: true, value: { space: "openai-768", confirm_external: true } });
});

test("a typed key goes with its provider; Gemini never sends a base URL", () => {
  const openai = parseEmbeddingsForm(
    form({ space: "openai-768", confirm_external: "on", api_key: " sk-test-12345678 ", base_url: "https://example.com/v1", model: "m" }),
    SPACES,
    NO_KEY,
  );
  assert.deepEqual(openai, {
    ok: true,
    value: {
      space: "openai-768",
      confirm_external: true,
      key: { provider: "openai", api_key: "sk-test-12345678", model: "m", base_url: "https://example.com/v1" },
    },
  });
  const gemini = parseEmbeddingsForm(
    form({ space: "gemini-768", confirm_external: "on", api_key: "AIza-test-1234", base_url: "https://evil.example" }),
    SPACES,
    OPENAI_KEY,
  );
  assert.equal(gemini.ok && gemini.value.key?.base_url, "");
  assert.equal(parseEmbeddingsForm(form({ space: "gemini-768", confirm_external: "on", api_key: "short" }), SPACES, NO_KEY).ok, false);
  assert.equal(
    parseEmbeddingsForm(form({ space: "openai-768", confirm_external: "on", api_key: "sk-test-12345678", base_url: "ftp://x" }), SPACES, NO_KEY).ok,
    false,
  );
});

test("the summary says what a choice will do", () => {
  const status = { active: SPACES[0], next: null };
  assert.equal(switchSummary(status, "hashing-v1"), "Already in use.");
  assert.match(switchSummary(status, "leaf-ir-768"), /keeps using Hashing until all of them are done/);
  const moving = { active: SPACES[0], next: SPACES[1] };
  assert.equal(switchSummary(moving, "hashing-v1"), "Stops moving to Local model; search stays on Hashing.");
  assert.equal(switchSummary(moving, "leaf-ir-768"), "Retries the documents that failed.");
});
