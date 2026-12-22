-- BYOK answers gain a third provider: Gemini through an AI Studio API key
-- (generativelanguage.googleapis.com), next to anthropic and any
-- OpenAI-compatible endpoint. Like anthropic it uses the gateway's base URL,
-- so base_url stays null for it.

-- +goose Up
ALTER TABLE tenant_model_keys DROP CONSTRAINT tenant_model_keys_provider_check;
ALTER TABLE tenant_model_keys ADD CONSTRAINT tenant_model_keys_provider_check
    CHECK (provider IN ('anthropic', 'openai', 'gemini'));

-- +goose Down
DELETE FROM tenant_model_keys WHERE provider = 'gemini';
ALTER TABLE tenant_model_keys DROP CONSTRAINT tenant_model_keys_provider_check;
ALTER TABLE tenant_model_keys ADD CONSTRAINT tenant_model_keys_provider_check
    CHECK (provider IN ('anthropic', 'openai'));
