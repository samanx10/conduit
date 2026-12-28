-- +goose Up
CREATE TABLE slack_installs (
    tenant_id text REFERENCES tenants(id) ON DELETE CASCADE,
    team_id text,
    team_name text NOT NULL,
    token_sealed bytea NOT NULL,
    installed_by text NOT NULL,
    revoked_at timestamptz,
    PRIMARY KEY (tenant_id, team_id)
);
CREATE INDEX slack_installs_team ON slack_installs (team_id);
CREATE TABLE slack_identities (
    tenant_id text,
    team_id text,
    slack_user text,
    user_id text NOT NULL,
    linked_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, team_id, slack_user),
    FOREIGN KEY (tenant_id, team_id) REFERENCES slack_installs ON DELETE CASCADE
);
CREATE TABLE slack_states (
    hash bytea PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    user_id text NOT NULL,
    browser_hash bytea NOT NULL,
    expires_at timestamptz NOT NULL
);
CREATE TABLE slack_link_codes (
    hash bytea PRIMARY KEY,
    tenant_id text NOT NULL,
    team_id text NOT NULL,
    slack_user text NOT NULL,
    expires_at timestamptz NOT NULL,
    FOREIGN KEY (tenant_id, team_id) REFERENCES slack_installs ON DELETE CASCADE
);
ALTER TABLE notification_channels
    DROP CONSTRAINT notification_channels_kind_check,
    ADD CONSTRAINT notification_channels_kind_check CHECK (kind IN ('webhook', 'slack', 'email', 'slack_app')),
    ADD COLUMN slack_team text,
    ADD COLUMN slack_channel text,
    ADD FOREIGN KEY (tenant_id, slack_team) REFERENCES slack_installs ON DELETE CASCADE,
    ADD CONSTRAINT slack_channel_target CHECK (
        (kind = 'slack_app' AND slack_team IS NOT NULL AND slack_channel IS NOT NULL)
        OR (kind <> 'slack_app' AND slack_team IS NULL AND slack_channel IS NULL));
CREATE UNIQUE INDEX slack_channel_unique ON notification_channels (tenant_id, slack_team, slack_channel) WHERE kind = 'slack_app';
CREATE TABLE slack_messages (
    team_id text,
    slack_channel text,
    ts text,
    tenant_id text NOT NULL,
    channel_id uuid NOT NULL REFERENCES notification_channels(id) ON DELETE CASCADE,
    call_id uuid NOT NULL,
    args_hash text,
    PRIMARY KEY (team_id, slack_channel, ts),
    FOREIGN KEY (tenant_id, team_id) REFERENCES slack_installs ON DELETE CASCADE
);
CREATE INDEX slack_messages_call ON slack_messages (channel_id, call_id);
CREATE TABLE slack_actions (
    dedupe_key bytea PRIMARY KEY,
    tenant_id text NOT NULL,
    team_id text NOT NULL,
    call_id uuid NOT NULL,
    slack_user text NOT NULL,
    approve boolean NOT NULL,
    args_hash text NOT NULL,
    response_sealed bytea NOT NULL,
    reason text NOT NULL DEFAULT '',
    attempts integer NOT NULL DEFAULT 0,
    next_at timestamptz NOT NULL DEFAULT now(),
    done_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, team_id) REFERENCES slack_installs ON DELETE CASCADE
);
CREATE INDEX slack_actions_due ON slack_actions (next_at) WHERE done_at IS NULL;
GRANT SELECT, INSERT, DELETE ON slack_states, slack_link_codes, slack_messages TO conduit_gateway;
GRANT SELECT, INSERT, DELETE ON slack_actions, slack_identities, slack_installs TO conduit_gateway;
GRANT UPDATE (attempts, next_at, done_at) ON slack_actions TO conduit_gateway;
GRANT UPDATE (user_id, linked_at) ON slack_identities TO conduit_gateway;
GRANT UPDATE (team_name, token_sealed, installed_by, revoked_at) ON slack_installs TO conduit_gateway;
GRANT UPDATE (target_hint) ON notification_channels TO conduit_gateway;

-- +goose StatementBegin
CREATE FUNCTION workspace_admin_count(p_tenant text) RETURNS integer
LANGUAGE plpgsql STABLE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    admins integer;
BEGIN
    IF to_regclass('public.member') IS NULL OR to_regclass('public.organization') IS NULL THEN
        RETURN NULL;
    END IF;
    EXECUTE 'SELECT count(DISTINCT m."userId") FROM public.member m
             JOIN public.organization o ON o.id = m."organizationId"
             WHERE o.id = $1 AND string_to_array(m.role, '','') && ARRAY[''admin'', ''owner'']'
        INTO admins USING p_tenant;
    RETURN admins;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION workspace_admin_count(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION workspace_admin_count(text) TO conduit_gateway;

-- +goose Down
DROP FUNCTION workspace_admin_count(text);
DROP TABLE slack_actions, slack_messages, slack_states, slack_link_codes, slack_identities;
DELETE FROM notification_channels WHERE kind = 'slack_app';
REVOKE UPDATE (target_hint) ON notification_channels FROM conduit_gateway;
ALTER TABLE notification_channels
    DROP COLUMN slack_channel, DROP COLUMN slack_team,
    DROP CONSTRAINT notification_channels_kind_check,
    ADD CONSTRAINT notification_channels_kind_check CHECK (kind IN ('webhook', 'slack', 'email'));
DROP TABLE slack_installs;
