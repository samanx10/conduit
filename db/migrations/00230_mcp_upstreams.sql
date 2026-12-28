-- MCP servers a workspace connects (Phase 11, C2). The gateway lists each
-- server's tools into the workspace's catalog (00220) and calls them through
-- the same pipeline as every other tool.
--
-- mcp_upstreams: one connected server. slug prefixes its tools' names
--   (github__create_issue) and never changes. credential_sealed is the value of
--   auth_header, sealed with CONDUIT_SECRETS_KEY and bound to the tenant and
--   this row. A server set to use a header may still be waiting for its value
--   (a config file declares the header, never the secret). status and
--   last_error are the last sync's outcome. updated_at moves only when a person
--   changes the connection: a sync that started before then is thrown away.
--   managed_by marks a server a config file manages.
-- tools gains upstream_id, and read_only_hint: what the server says about the
--   tool. It is shown to the person reviewing and decides nothing.
--
-- The gateway may now write tools, but only a workspace's own: a trigger keeps
-- the built-in rows to the schema owner, so a bug or an injection there can't
-- turn reset_password into a low-risk tool.

-- +goose Up
CREATE TABLE mcp_upstreams (
    id                uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id         text        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    slug              text        NOT NULL CHECK (slug ~ '^[a-z][a-z0-9]{0,15}$'),
    name              text        NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80),
    url               text        NOT NULL CHECK (char_length(url) <= 2048),
    auth_kind         text        NOT NULL CHECK (auth_kind IN ('none', 'header')),
    auth_header       text        CHECK (auth_header ~ '^[A-Za-z0-9-]{1,64}$'),
    credential_sealed bytea,
    enabled           boolean     NOT NULL DEFAULT true,
    status            text        NOT NULL DEFAULT 'pending'
                                  CHECK (status IN ('pending', 'ok', 'unreachable', 'auth_failed', 'invalid')),
    last_error        text        CHECK (char_length(last_error) <= 500),
    last_synced_at    timestamptz,
    next_sync_at      timestamptz NOT NULL DEFAULT now(),
    lease_until       timestamptz,
    managed_by        jsonb,
    created_by        text        NOT NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    CHECK ((auth_kind = 'header') = (auth_header IS NOT NULL)),
    CHECK (credential_sealed IS NULL OR auth_kind = 'header'),
    UNIQUE (tenant_id, slug)
);
CREATE INDEX mcp_upstreams_due_idx ON mcp_upstreams (next_sync_at) WHERE enabled;

ALTER TABLE tools
    ADD COLUMN upstream_id    uuid REFERENCES mcp_upstreams (id) ON DELETE CASCADE,
    ADD COLUMN read_only_hint boolean NOT NULL DEFAULT false;
-- 00220 let mcp tools exist before there was anything to import them from.
DELETE FROM grants g USING tools t WHERE t.kind = 'mcp' AND t.name = g.tool_name AND t.tenant_id = g.tenant_id;
DELETE FROM tools WHERE kind = 'mcp';
ALTER TABLE tools
    ADD CONSTRAINT tools_upstream_owner CHECK ((kind = 'mcp') = (upstream_id IS NOT NULL)),
    ADD CONSTRAINT tools_upstream_name UNIQUE (upstream_id, upstream_name);

-- +goose StatementBegin
CREATE FUNCTION tools_guard_builtins() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF ((TG_OP <> 'INSERT' AND OLD.tenant_id IS NULL) OR (TG_OP <> 'DELETE' AND NEW.tenant_id IS NULL))
       AND NOT pg_has_role(current_user, (SELECT relowner FROM pg_class WHERE oid = TG_RELID), 'USAGE') THEN
        RAISE EXCEPTION 'built-in tools are changed by migrations only'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER tools_guard_builtins BEFORE INSERT OR UPDATE OR DELETE ON tools
    FOR EACH ROW EXECUTE FUNCTION tools_guard_builtins();

-- Runtime grants (rules in 00100_runtime_roles.sql). slug, tenant and creator
-- are written once.
GRANT SELECT, INSERT, DELETE ON mcp_upstreams TO conduit_gateway;
GRANT UPDATE (name, url, auth_kind, auth_header, credential_sealed, enabled, status, last_error, last_synced_at,
              next_sync_at, lease_until, managed_by, updated_at) ON mcp_upstreams TO conduit_gateway;
GRANT INSERT, DELETE ON tools TO conduit_gateway;
GRANT UPDATE (title, description, input_schema, risk, spec_hash, review_state, pending_spec, read_only_hint, updated_at)
    ON tools TO conduit_gateway;

-- +goose Down
REVOKE UPDATE (title, description, input_schema, risk, spec_hash, review_state, pending_spec, read_only_hint, updated_at)
    ON tools FROM conduit_gateway;
REVOKE INSERT, DELETE ON tools FROM conduit_gateway;
REVOKE ALL ON mcp_upstreams FROM conduit_gateway;
DROP TRIGGER tools_guard_builtins ON tools;
DROP FUNCTION tools_guard_builtins();
DELETE FROM grants g USING tools t WHERE t.kind = 'mcp' AND t.name = g.tool_name AND t.tenant_id = g.tenant_id;
DELETE FROM tools WHERE kind = 'mcp';
ALTER TABLE tools
    DROP CONSTRAINT tools_upstream_name,
    DROP CONSTRAINT tools_upstream_owner,
    DROP COLUMN read_only_hint,
    DROP COLUMN upstream_id;
DROP TABLE mcp_upstreams;
