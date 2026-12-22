// The BYOK answer providers the gateway accepts (gateway/internal/answer).
// Conduit is not tied to one model vendor: a workspace picks one of these and
// pays with its own key; with no key, answers come from the offline fake.

export const PROVIDERS = ["anthropic", "openai", "gemini"] as const;

export type Provider = (typeof PROVIDERS)[number];

export const PROVIDER_LABEL: Record<Provider, string> = {
  anthropic: "Anthropic",
  openai: "OpenAI-compatible",
  gemini: "Google Gemini",
};

/** Default model per provider, as the gateway applies it when the field is left empty. */
export const DEFAULT_MODEL: Record<Provider, string> = {
  anthropic: "claude-sonnet-5-5",
  openai: "gpt-4.1-mini",
  gemini: "gemini-3.5-flash",
};

export function isProvider(value: string): value is Provider {
  return (PROVIDERS as readonly string[]).includes(value);
}

/** Only OpenAI-compatible endpoints take a base URL; the others use the gateway's. */
export function takesBaseURL(provider: Provider): boolean {
  return provider === "openai";
}
