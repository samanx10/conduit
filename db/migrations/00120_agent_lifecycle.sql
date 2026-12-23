-- Agent lifecycle (Phase 8, W2): descriptions, groups, last-seen times,
-- secret rotation with an overlap window, per-agent MCP keys and sample-data
-- tags (audit findings CUX-15, CPR-06, CPR-10, CBE-02, CBE-17, CPR-16, CBE-21).
--
-- agents gains:
--   description            free text shown on the Agents page
--   groups                 document ACL groups the agent reads as (CPR-10):
--                          stage 2 puts them in the retrieval scope, so an
--                          agent sees a restricted document only when one of
--                          its groups is on the document's ACL
--   last_token_at          last successful /oauth/token, written at most once
--   last_call_at           a minute per agent, so a busy agent costs no writes
--   secret_hash_alg        argon2id, or hmac-sha256 once CONDUIT_SECRET_PEPPER
--                          is set (ADR-010); old hashes are rehashed on the
--                          next successful token request
--   prev_secret_hash       the secret replaced by a rotation, accepted until
--   prev_secret_expires_at so clients can switch without downtime
--
-- agent_mcp_keys are long-lived, revocable bearer keys for MCP clients that
-- can't do client credentials (Claude Code, Cursor, Claude Desktop through
-- mcp-remote): cak_<id>_<secret>. Only a SHA-256 (or peppered HMAC) of the
-- 256-bit secret is kept. They are accepted on /mcp only, and every request
-- checks the key's expiry and revocation and its agent's revocation (ADR-010).
--
-- directory_users and mock_accounts gain is_sample: rows of the fictional
-- sample company. A new workspace no longer gets them on its first agent;
-- they arrive with the sample corpus or a preset's "add sample people" option,
-- and clear_sample_directory removes them.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE agents
    ADD COLUMN description            text        NOT NULL DEFAULT ''
        CHECK (char_length(description) <= 500),
    ADD COLUMN groups                 text[]      NOT NULL DEFAULT '{}'
        CHECK (cardinality(groups) <= 20 AND array_position(groups, NULL) IS NULL),
    ADD COLUMN last_token_at          timestamptz,
    ADD COLUMN last_call_at           timestamptz,
    ADD COLUMN secret_hash_alg        text        NOT NULL DEFAULT 'argon2id'
        CHECK (secret_hash_alg IN ('argon2id', 'hmac-sha256')),
    ADD COLUMN prev_secret_hash       text,
    ADD COLUMN prev_secret_expires_at timestamptz,
    ADD COLUMN secret_rotated_at      timestamptz,
    ADD CONSTRAINT agents_prev_secret_pair
        CHECK ((prev_secret_hash IS NULL) = (prev_secret_expires_at IS NULL));

CREATE TABLE agent_mcp_keys (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    text        NOT NULL,
    agent_id     uuid        NOT NULL REFERENCES agents (id) ON DELETE CASCADE,
    name         text        NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80),
    secret_hash  text        NOT NULL,
    -- The key's last four characters, so a list can tell keys apart.
    last4        text        NOT NULL CHECK (char_length(last4) = 4),
    created_by   text        NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    -- Every key expires; the longest a person can pick is a year.
    expires_at   timestamptz NOT NULL,
    -- Written at most once a minute per key.
    last_used_at timestamptz,
    revoked_at   timestamptz,
    CHECK (expires_at > created_at AND expires_at <= created_at + interval '366 days')
);
CREATE INDEX agent_mcp_keys_agent_idx ON agent_mcp_keys (tenant_id, agent_id, created_at DESC);

ALTER TABLE directory_users ADD COLUMN is_sample boolean NOT NULL DEFAULT false;
ALTER TABLE mock_accounts ADD COLUMN is_sample boolean NOT NULL DEFAULT false;

-- Every row so far is the sample company: the seeds of 00020/00030/00070 and
-- the copies seed_sample_directory made into self-serve workspaces.
UPDATE directory_users SET is_sample = true
WHERE email LIKE '%@acme.example' OR email LIKE '%@globex.example';
UPDATE mock_accounts SET is_sample = true
WHERE email LIKE '%@acme.example' OR email LIKE '%@globex.example';

-- Same people as before (00070), now tagged. Still a no-op for a workspace
-- that already has a directory or accounts of its own.
CREATE OR REPLACE FUNCTION seed_sample_directory(tenant text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
    IF tenant IS NULL OR length(tenant) = 0
       OR EXISTS (SELECT 1 FROM directory_users WHERE tenant_id = tenant)
       OR EXISTS (SELECT 1 FROM mock_accounts WHERE tenant_id = tenant) THEN
        RETURN;
    END IF;
    INSERT INTO directory_users (tenant_id, email, name, department, status, is_sample) VALUES
        (tenant, 'dana.lee@acme.example', 'Dana Lee', 'Finance', 'active', true),
        (tenant, 'sam.ortiz@acme.example', 'Sam Ortiz', 'Engineering', 'active', true),
        (tenant, 'priya.nair@acme.example', 'Priya Nair', 'Security', 'active', true),
        (tenant, 'tom.berg@acme.example', 'Tom Berg', 'Sales', 'suspended', true),
        (tenant, 'finance-admin@acme.example', 'Finance Admin', 'Finance', 'active', true)
    ON CONFLICT DO NOTHING;
    INSERT INTO mock_accounts (tenant_id, email, is_sample) VALUES
        (tenant, 'dana.lee@acme.example', true),
        (tenant, 'sam.ortiz@acme.example', true),
        (tenant, 'priya.nair@acme.example', true),
        (tenant, 'priya.n@acme.example', true),
        (tenant, 'tom.berg@acme.example', true),
        (tenant, 'finance-admin@acme.example', true)
    ON CONFLICT DO NOTHING;
END;
$$;

-- Removes a workspace's sample people and accounts and returns how many rows
-- went. Rows the workspace added itself (is_sample false) stay. Like the seed,
-- it runs as the owner, so the gateway needs no DELETE on either table.
CREATE FUNCTION clear_sample_directory(tenant text) RETURNS integer
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
    people integer;
    accounts integer;
BEGIN
    IF tenant IS NULL OR length(tenant) = 0 THEN
        RETURN 0;
    END IF;
    DELETE FROM directory_users WHERE tenant_id = tenant AND is_sample;
    GET DIAGNOSTICS people = ROW_COUNT;
    DELETE FROM mock_accounts WHERE tenant_id = tenant AND is_sample;
    GET DIAGNOSTICS accounts = ROW_COUNT;
    RETURN people + accounts;
END;
$$;
-- +goose StatementEnd

REVOKE EXECUTE ON FUNCTION seed_sample_directory(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION seed_sample_directory(text) TO conduit_gateway;
REVOKE EXECUTE ON FUNCTION clear_sample_directory(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION clear_sample_directory(text) TO conduit_gateway;

-- Runtime grants (see 00100_runtime_roles.sql for the rules). Rename, groups,
-- description, rotation (current and previous hash), the rehash on login and
-- the throttled last-seen writes. revoked_at was granted in 00100.
GRANT UPDATE (name, description, groups, secret_hash, secret_hash_alg, prev_secret_hash,
              prev_secret_expires_at, secret_rotated_at, last_token_at, last_call_at)
    ON agents TO conduit_gateway;
-- MCP keys are created, looked up, touched and revoked; never deleted.
GRANT SELECT, INSERT ON agent_mcp_keys TO conduit_gateway;
GRANT UPDATE (last_used_at, revoked_at) ON agent_mcp_keys TO conduit_gateway;

-- +goose Down
-- +goose StatementBegin
REVOKE ALL ON agent_mcp_keys FROM conduit_gateway;
REVOKE UPDATE (name, description, groups, secret_hash, secret_hash_alg, prev_secret_hash,
               prev_secret_expires_at, secret_rotated_at, last_token_at, last_call_at)
    ON agents FROM conduit_gateway;
DROP FUNCTION clear_sample_directory(text);
DROP TABLE agent_mcp_keys;
ALTER TABLE mock_accounts DROP COLUMN is_sample;
ALTER TABLE directory_users DROP COLUMN is_sample;
ALTER TABLE agents
    DROP CONSTRAINT agents_prev_secret_pair,
    DROP COLUMN secret_rotated_at,
    DROP COLUMN prev_secret_expires_at,
    DROP COLUMN prev_secret_hash,
    DROP COLUMN secret_hash_alg,
    DROP COLUMN last_call_at,
    DROP COLUMN last_token_at,
    DROP COLUMN groups,
    DROP COLUMN description;
-- +goose StatementEnd
-- Back to 00070's body (with 00100's SECURITY DEFINER): is_sample is gone.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION seed_sample_directory(tenant text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
    IF tenant IS NULL OR length(tenant) = 0
       OR EXISTS (SELECT 1 FROM directory_users WHERE tenant_id = tenant)
       OR EXISTS (SELECT 1 FROM mock_accounts WHERE tenant_id = tenant) THEN
        RETURN;
    END IF;
    INSERT INTO directory_users (tenant_id, email, name, department, status) VALUES
        (tenant, 'dana.lee@acme.example', 'Dana Lee', 'Finance', 'active'),
        (tenant, 'sam.ortiz@acme.example', 'Sam Ortiz', 'Engineering', 'active'),
        (tenant, 'priya.nair@acme.example', 'Priya Nair', 'Security', 'active'),
        (tenant, 'tom.berg@acme.example', 'Tom Berg', 'Sales', 'suspended'),
        (tenant, 'finance-admin@acme.example', 'Finance Admin', 'Finance', 'active')
    ON CONFLICT DO NOTHING;
    INSERT INTO mock_accounts (tenant_id, email) VALUES
        (tenant, 'dana.lee@acme.example'),
        (tenant, 'sam.ortiz@acme.example'),
        (tenant, 'priya.nair@acme.example'),
        (tenant, 'priya.n@acme.example'),
        (tenant, 'tom.berg@acme.example'),
        (tenant, 'finance-admin@acme.example')
    ON CONFLICT DO NOTHING;
END;
$$;
-- +goose StatementEnd
