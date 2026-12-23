-- Workspace access (Phase 8, W1): per-workspace settings, admin API keys and
-- the admin change log (audit findings CPR-01, CBE-07, CBE-09).
--
-- workspace_settings holds what a workspace decides about itself. A row is
-- optional: a missing row means every default below. Later migrations add
-- columns here (00140 adds audit_retention_days) instead of new tables.
--
-- admin_api_keys are workspace-scoped keys for scripts and CI (cdk_<id>_<secret>).
-- Only an argon2id hash of the secret is kept. A key resolves to a principal
-- whose role follows its scope: read = read-only member, write = member,
-- admin = admin. Keys are revoked, never deleted, so the change log keeps its
-- meaning.
--
-- admin_events is the log of what people change: agents, grants, tools, the
-- model key, documents, members, keys, policies, channels and the workspace
-- itself. It is written by gateway/internal/adminlog.Record in the same
-- transaction as the change, so a change and its row commit together or not
-- at all. Append-only like audit_events: the trigger refuses UPDATE, DELETE
-- and TRUNCATE for every role, and the runtime role may only insert and read.
-- No foreign keys: a row outlives the agent, document or workspace it names.

-- +goose Up
-- +goose StatementBegin
CREATE TABLE workspace_settings (
    tenant_id           text        PRIMARY KEY REFERENCES tenants (id) ON DELETE CASCADE,
    -- A person may approve a call made by an agent they created only when this
    -- is on, or when they are the workspace's only admin (assumption A3).
    allow_self_approval boolean     NOT NULL DEFAULT false,
    -- Set when the owner deletes the workspace; every route then answers 403.
    closed_at           timestamptz,
    closed_by           text,
    updated_by          text        NOT NULL,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE admin_api_keys (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    text        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    name         text        NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80),
    scope        text        NOT NULL CHECK (scope IN ('read', 'write', 'admin')),
    secret_hash  text        NOT NULL,
    -- The secret's last four characters, so a list can tell keys apart.
    last4        text        NOT NULL CHECK (char_length(last4) = 4),
    created_by   text        NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz,
    -- Written at most once a minute per key, not on every request.
    last_used_at timestamptz,
    revoked_at   timestamptz,
    CHECK (expires_at IS NULL OR expires_at > created_at)
);
CREATE INDEX admin_api_keys_tenant_idx ON admin_api_keys (tenant_id, created_at DESC);

CREATE TABLE admin_events (
    id          bigserial   PRIMARY KEY,
    tenant_id   text        NOT NULL CHECK (tenant_id <> ''),
    -- Who: a user id from the human token, "apikey:<id>", or a tool name such
    -- as "seed-agent" for changes made outside the API.
    actor       text        NOT NULL CHECK (actor <> ''),
    -- The actor's display name when it was made (name, else email), for lists.
    actor_name  text        NOT NULL DEFAULT '',
    -- <noun>.<verb>, e.g. agent.create, grant.remove, model_key.set.
    action      text        NOT NULL CHECK (action ~ '^[a-z][a-z_]*(\.[a-z][a-z_]*)+$'),
    target_type text        NOT NULL CHECK (target_type ~ '^[a-z][a-z_]*$'),
    target_id   text        NOT NULL DEFAULT '',
    -- What changed, never a secret. Capped at 8 KiB by the gateway.
    detail      jsonb       NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(detail) = 'object'),
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX admin_events_tenant_idx ON admin_events (tenant_id, id DESC);
CREATE INDEX admin_events_target_idx ON admin_events (tenant_id, target_type, target_id, id DESC);

CREATE FUNCTION admin_events_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'admin_events is append-only (% refused)', TG_OP
        USING ERRCODE = 'insufficient_privilege';
END;
$$;
CREATE TRIGGER admin_events_no_update_delete
    BEFORE UPDATE OR DELETE ON admin_events
    FOR EACH ROW EXECUTE FUNCTION admin_events_append_only();
CREATE TRIGGER admin_events_no_truncate
    BEFORE TRUNCATE ON admin_events
    FOR EACH STATEMENT EXECUTE FUNCTION admin_events_append_only();
-- +goose StatementEnd

-- Runtime grants (see 00100_runtime_roles.sql for the rules).
-- Settings are upserted (ON CONFLICT DO UPDATE sets these columns).
GRANT SELECT, INSERT ON workspace_settings TO conduit_gateway;
GRANT UPDATE (allow_self_approval, closed_at, closed_by, updated_by, updated_at)
    ON workspace_settings TO conduit_gateway;
-- Keys are created, looked up, touched and revoked; never deleted.
GRANT SELECT, INSERT ON admin_api_keys TO conduit_gateway;
GRANT UPDATE (last_used_at, revoked_at) ON admin_api_keys TO conduit_gateway;
-- Append-only by privilege as well as by trigger.
GRANT SELECT, INSERT ON admin_events TO conduit_gateway;
GRANT USAGE ON SEQUENCE admin_events_id_seq TO conduit_gateway;
-- Members, invitations, groups and the workspace name live in Better Auth's
-- tables, so the web app records those changes itself. Insert only: it never
-- reads or rewrites the log.
GRANT INSERT ON admin_events TO conduit_web;
GRANT USAGE ON SEQUENCE admin_events_id_seq TO conduit_web;

-- Workspaces are Better Auth organizations (Phase 8 W1 item 2): the
-- organization plugin adds organization, member, invitation, team and
-- teamMember. Same rule as 00100: grant whichever exist now; `migrate logins`
-- calls this again after `pnpm auth:migrate` creates the rest.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION grant_auth_tables() RETURNS void
LANGUAGE plpgsql AS $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['user', 'session', 'account', 'verification', 'jwks', 'rateLimit',
                             'organization', 'member', 'invitation', 'team', 'teamMember'] LOOP
        IF to_regclass(format('public.%I', t)) IS NOT NULL THEN
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON public.%I TO conduit_web', t);
        END IF;
    END LOOP;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION grant_auth_tables() FROM PUBLIC;
SELECT grant_auth_tables();

-- +goose Down
-- +goose StatementBegin
-- Back to 00100's list. Grants already made on the organization tables stay
-- until those tables are dropped (Better Auth's CLI owns them).
CREATE OR REPLACE FUNCTION grant_auth_tables() RETURNS void
LANGUAGE plpgsql AS $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['user', 'session', 'account', 'verification', 'jwks', 'rateLimit'] LOOP
        IF to_regclass(format('public.%I', t)) IS NOT NULL THEN
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON public.%I TO conduit_web', t);
        END IF;
    END LOOP;
END;
$$;
REVOKE ALL ON admin_events, admin_api_keys, workspace_settings FROM conduit_gateway, conduit_web;
REVOKE ALL ON SEQUENCE admin_events_id_seq FROM conduit_gateway, conduit_web;
DROP TABLE admin_events;
DROP FUNCTION admin_events_append_only();
DROP TABLE admin_api_keys;
DROP TABLE workspace_settings;
-- +goose StatementEnd
