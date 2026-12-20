-- BYOK: one answer-model provider key per tenant.
--
-- key_sealed is AES-256-GCM (nonce || ciphertext) under the gateway's
-- CONDUIT_SECRETS_KEY, with the tenant id as additional data, so a row copied
-- into another tenant does not decrypt. The plaintext key is never stored and
-- never returned by the API; key_last4 is what the settings page shows.

-- +goose Up
CREATE TABLE tenant_model_keys (
    tenant_id  text        PRIMARY KEY REFERENCES tenants (id) ON DELETE CASCADE,
    provider   text        NOT NULL CHECK (provider IN ('anthropic', 'openai')),
    model      text        NOT NULL,
    -- Only for openai-compatible providers; anthropic uses the gateway's URL.
    base_url   text,
    key_sealed bytea       NOT NULL,
    key_last4  text        NOT NULL,
    updated_by text        NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE tenant_model_keys;
