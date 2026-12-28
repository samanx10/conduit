-- Signing the CLI in from a browser (Phase 11, C3). The CLI asks for a code,
-- a person in the dashboard checks it matches their terminal and approves,
-- and the CLI collects a short-lived API key exactly once. Only a hash of the
-- device code is kept, and the key is made when it is collected.

-- +goose Up
-- +goose StatementBegin
CREATE TABLE cli_logins (
    device_hash    text        PRIMARY KEY,
    user_code      text        NOT NULL,
    -- What the machine calls itself. Anyone can claim any name.
    client_name    text        NOT NULL CHECK (char_length(client_name) BETWEEN 1 AND 64),
    tenant_id      text        REFERENCES tenants (id) ON DELETE CASCADE,
    status         text        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'denied', 'claimed')),
    approver       text,
    approver_name  text,
    created_at     timestamptz NOT NULL DEFAULT now(),
    expires_at     timestamptz NOT NULL,
    last_polled_at timestamptz,
    CHECK (status NOT IN ('approved', 'claimed') OR (tenant_id IS NOT NULL AND approver IS NOT NULL))
);
CREATE UNIQUE INDEX cli_logins_pending_code_idx ON cli_logins (user_code) WHERE status = 'pending';

-- A key the CLI holds can do less than one a person made (server/cli_keys.go).
ALTER TABLE admin_api_keys ADD COLUMN origin text NOT NULL DEFAULT 'web' CHECK (origin IN ('web', 'cli'));

REVOKE ALL ON cli_logins FROM conduit_gateway, conduit_web;
GRANT SELECT, INSERT, DELETE ON cli_logins TO conduit_gateway;
GRANT UPDATE (status, tenant_id, approver, approver_name, last_polled_at) ON cli_logins TO conduit_gateway;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE admin_api_keys DROP COLUMN origin;
DROP TABLE cli_logins;
-- +goose StatementEnd
