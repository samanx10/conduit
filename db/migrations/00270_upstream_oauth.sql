-- +goose Up
ALTER TABLE mcp_upstreams
    DROP CONSTRAINT mcp_upstreams_auth_kind_check,
    ADD CONSTRAINT mcp_upstreams_auth_kind_check CHECK (auth_kind IN ('none', 'header', 'oauth'));
CREATE TABLE upstream_oauth (
    upstream_id uuid PRIMARY KEY REFERENCES mcp_upstreams(id) ON DELETE CASCADE,
    sealed bytea NOT NULL,
    expires_at timestamptz,
    scopes text NOT NULL DEFAULT '',
    failed boolean NOT NULL DEFAULT false
);
CREATE TABLE upstream_oauth_states (
    upstream_id uuid PRIMARY KEY REFERENCES mcp_upstreams(id) ON DELETE CASCADE,
    state_hash bytea UNIQUE NOT NULL,
    browser_hash bytea NOT NULL,
    user_id text NOT NULL,
    sealed bytea NOT NULL,
    expires_at timestamptz NOT NULL
);
GRANT SELECT, INSERT, DELETE ON upstream_oauth, upstream_oauth_states TO conduit_gateway;
GRANT UPDATE (sealed, expires_at, scopes, failed) ON upstream_oauth TO conduit_gateway;

ALTER TABLE notification_outbox DROP CONSTRAINT notification_outbox_event_check,
    ADD CONSTRAINT notification_outbox_event_check CHECK (event IN
        ('call.held', 'call.decided', 'call.expired', 'call.withdrawn', 'channel.test', 'upstream.auth_failed'));

-- +goose Down
DELETE FROM notification_outbox WHERE event='upstream.auth_failed';
ALTER TABLE notification_outbox DROP CONSTRAINT notification_outbox_event_check,
    ADD CONSTRAINT notification_outbox_event_check CHECK (event IN
        ('call.held', 'call.decided', 'call.expired', 'call.withdrawn', 'channel.test'));
DROP TABLE upstream_oauth_states, upstream_oauth;
UPDATE mcp_upstreams SET auth_kind='none', enabled=false, status='auth_failed',
    last_error='OAuth support was removed. Reconnect the server before enabling it.'
WHERE auth_kind='oauth';
ALTER TABLE mcp_upstreams
    DROP CONSTRAINT mcp_upstreams_auth_kind_check,
    ADD CONSTRAINT mcp_upstreams_auth_kind_check CHECK (auth_kind IN ('none', 'header'));
