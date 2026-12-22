import assert from "node:assert/strict";
import { test } from "node:test";

import { DEFAULT_MODEL, isProvider, PROVIDER_LABEL, PROVIDERS, takesBaseURL } from "./providers.ts";

test("the three BYOK providers are accepted, nothing else", () => {
  assert.deepEqual([...PROVIDERS], ["anthropic", "openai", "gemini"]);
  for (const p of PROVIDERS) {
    assert.ok(isProvider(p));
    assert.ok(PROVIDER_LABEL[p]);
    assert.ok(DEFAULT_MODEL[p]);
  }
  for (const p of ["", "fake", "vertex", "Gemini", "mistral"]) assert.equal(isProvider(p), false);
});

test("only OpenAI-compatible endpoints take a base URL", () => {
  assert.equal(takesBaseURL("openai"), true);
  assert.equal(takesBaseURL("anthropic"), false);
  assert.equal(takesBaseURL("gemini"), false);
});
