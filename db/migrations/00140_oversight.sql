-- Oversight (Phase 8, W3): approval policies, notification channels and their
-- outbox, collapsed status polls, a sample ring on summarised refusals, and
-- audit retention (audit findings CPR-07, CPR-08, CPR-14, CPR-20, CBE-18,
-- XDX-14).
--
-- approval_policies: per tool, and optionally per agent, what stage 6 does
--   with a call: allow (run it), hold (wait for a person) or deny. Without a
--   policy the tool's risk decides (high = hold). A policy can set the hold's
--   TTL and require that the person approving is not the agent's creator.
--   The row for one agent wins over the row for every agent.
-- notification_channels: where held, decided, expired and withdrawn calls are
--   announced: a signed webhook, a Slack incoming webhook or email. URLs and
--   the webhook signing secret are sealed with CONDUIT_SECRETS_KEY (AES-GCM,
--   the tenant id bound in), like BYOK keys.
-- notification_outbox: one row per channel and event, written in the same
--   transaction as the change it announces, and delivered with retries by
--   the gateway's dispatcher (SKIP LOCKED, so several gateways share it).
-- audit_poll_counts: an agent polling get_call_status on a call whose state
--   has not changed gets one audit row per state, and later identical polls
--   only count into it (like audit_refusal_counts).
-- audit_refusal_counts.samples: the last 10 refusals summarised into a row:
--   trace id, sha256 of the arguments, a redacted preview and when.
-- workspace_settings.audit_retention_days and audit_prunes: a workspace may
--   keep its audit log for a set number of days. `migrate prune-audit` runs
--   as the schema owner and deletes older rows in batches; nothing the
--   gateway runs as can delete them. audit_events stays append-only for every
--   other purpose: the trigger lets a DELETE through only inside a prune
--   transaction that names the tenant and the cutoff.

-- +goose Up
-- +goose StatementBegin
CREATE TABLE approval_policies (
    id                            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id                     text        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    tool_name                     text        NOT NULL CHECK (tool_name ~ '^[a-z][a-z0-9_]{1,62}$'),
    -- NULL: every agent in the workspace.
    agent_id                      uuid        REFERENCES agents (id) ON DELETE CASCADE,
    mode                          text        NOT NULL CHECK (mode IN ('allow', 'hold', 'deny')),
    -- How long a held call waits; NULL is the gateway default (APPROVAL_TTL).
    ttl_seconds                   integer     CHECK (ttl_seconds BETWEEN 60 AND 2592000),
    require_distinct_from_creator boolean     NOT NULL DEFAULT false,
    updated_by                    text        NOT NULL,
    created_at                    timestamptz NOT NULL DEFAULT now(),
    updated_at                    timestamptz NOT NULL DEFAULT now(),
    CHECK (mode = 'hold' OR (ttl_seconds IS NULL AND NOT require_distinct_from_creator)),
    UNIQUE NULLS NOT DISTINCT (tenant_id, tool_name, agent_id)
);

CREATE TABLE notification_channels (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id     text        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    kind          text        NOT NULL CHECK (kind IN ('webhook', 'slack', 'email')),
    name          text        NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80),
    -- webhook and slack: the URL, sealed. email: NULL.
    target_sealed bytea,
    -- What the list shows of the target: a host, never the full URL.
    target_hint   text        NOT NULL DEFAULT '' CHECK (char_length(target_hint) <= 200),
    -- webhook: the HMAC-SHA256 signing secret, sealed. Shown once.
    secret_sealed bytea,
    -- email: who gets it.
    recipients    text[]      NOT NULL DEFAULT '{}' CHECK (cardinality(recipients) <= 20),
    events        text[]      NOT NULL CHECK (
                      cardinality(events) >= 1
                      AND events <@ ARRAY['call.held', 'call.decided', 'call.expired', 'call.withdrawn']),
    enabled       boolean     NOT NULL DEFAULT true,
    created_by    text        NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    CHECK ((kind = 'email') = (target_sealed IS NULL)),
    CHECK ((kind = 'webhook') = (secret_sealed IS NOT NULL)),
    CHECK (kind <> 'email' OR cardinality(recipients) >= 1)
);
CREATE INDEX notification_channels_tenant_idx ON notification_channels (tenant_id, created_at);

CREATE TABLE notification_outbox (
    id              bigserial   PRIMARY KEY,
    tenant_id       text        NOT NULL,
    channel_id      uuid        NOT NULL REFERENCES notification_channels (id) ON DELETE CASCADE,
    event           text        NOT NULL CHECK (event IN (
                        'call.held', 'call.decided', 'call.expired', 'call.withdrawn', 'channel.test')),
    call_id         uuid,
    -- The message as of the change: what the call was, never a secret.
    payload         jsonb       NOT NULL CHECK (jsonb_typeof(payload) = 'object'),
    attempts        integer     NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    -- A dispatcher holds a row while it sends it; another one may take it
    -- after this passes (the first one died mid-send).
    lease_until     timestamptz,
    delivered_at    timestamptz,
    failed_at       timestamptz,
    last_status     integer,
    last_error      text        CHECK (char_length(last_error) <= 500),
    created_at      timestamptz NOT NULL DEFAULT now(),
    CHECK (delivered_at IS NULL OR failed_at IS NULL)
);
CREATE INDEX notification_outbox_due_idx ON notification_outbox (next_attempt_at)
    WHERE delivered_at IS NULL AND failed_at IS NULL;
CREATE INDEX notification_outbox_channel_idx ON notification_outbox (channel_id, id DESC);

CREATE TABLE audit_poll_counts (
    tenant_id      text        NOT NULL,
    agent_id       uuid        NOT NULL,
    call_id        uuid        NOT NULL,
    -- The state the poll saw, e.g. "pending" or "approved+executed".
    state          text        NOT NULL CHECK (char_length(state) <= 40),
    first_audit_id bigint      NOT NULL UNIQUE,
    -- Polls after the first that saw the same state.
    repeats        bigint      NOT NULL DEFAULT 0 CHECK (repeats >= 0),
    last_at        timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, agent_id, call_id, state)
);

CREATE FUNCTION audit_poll_counts_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.tenant_id, NEW.agent_id, NEW.call_id, NEW.state, NEW.first_audit_id)
       IS DISTINCT FROM (OLD.tenant_id, OLD.agent_id, OLD.call_id, OLD.state, OLD.first_audit_id)
       OR NEW.repeats < OLD.repeats THEN
        RAISE EXCEPTION 'audit_poll_counts: only repeats and last_at move, and the count only up'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER audit_poll_counts_guard
    BEFORE UPDATE ON audit_poll_counts
    FOR EACH ROW EXECUTE FUNCTION audit_poll_counts_guard();

ALTER TABLE audit_refusal_counts
    ADD COLUMN samples jsonb NOT NULL DEFAULT '[]'
        CHECK (jsonb_typeof(samples) = 'array' AND jsonb_array_length(samples) <= 10);

CREATE OR REPLACE FUNCTION audit_refusal_counts_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.tenant_id, NEW.agent_id, NEW.tool_name, NEW.decision, NEW.window_start, NEW.first_audit_id)
       IS DISTINCT FROM
       (OLD.tenant_id, OLD.agent_id, OLD.tool_name, OLD.decision, OLD.window_start, OLD.first_audit_id)
       OR NEW.suppressed_count < OLD.suppressed_count THEN
        RAISE EXCEPTION 'audit_refusal_counts: only suppressed_count, samples and last_at move, and the count only up'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NEW;
END;
$$;

ALTER TABLE workspace_settings
    ADD COLUMN audit_retention_days integer CHECK (audit_retention_days BETWEEN 7 AND 3650);

CREATE TABLE audit_prunes (
    id             bigserial   PRIMARY KEY,
    tenant_id      text        NOT NULL,
    retention_days integer     NOT NULL,
    cutoff         timestamptz NOT NULL,
    deleted_events bigint      NOT NULL DEFAULT 0,
    run_by         text        NOT NULL DEFAULT current_user,
    started_at     timestamptz NOT NULL DEFAULT now(),
    finished_at    timestamptz
);
CREATE INDEX audit_prunes_tenant_idx ON audit_prunes (tenant_id, id DESC);

-- Append-only, except for a prune: a DELETE passes only when the transaction
-- set conduit.audit_prune_tenant to the row's tenant and
-- conduit.audit_prune_before to a time after the row was written. Only the
-- schema owner can delete at all (the runtime roles have no DELETE), and the
-- owner could drop this trigger anyway: this keeps a prune to what it says.
CREATE OR REPLACE FUNCTION audit_events_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    prune_tenant text := nullif(current_setting('conduit.audit_prune_tenant', true), '');
    prune_before text := nullif(current_setting('conduit.audit_prune_before', true), '');
BEGIN
    IF TG_OP = 'DELETE' AND prune_tenant IS NOT NULL AND prune_before IS NOT NULL
       AND OLD.tenant_id = prune_tenant AND OLD.created_at < prune_before::timestamptz THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'audit_events is append-only (% refused)', TG_OP
        USING ERRCODE = 'insufficient_privilege';
END;
$$;
-- +goose StatementEnd

-- Runtime grants (see 00100_runtime_roles.sql for the rules).
GRANT SELECT, INSERT, DELETE ON approval_policies TO conduit_gateway;
GRANT UPDATE (mode, ttl_seconds, require_distinct_from_creator, updated_by, updated_at)
    ON approval_policies TO conduit_gateway;
-- Policies and channels need the workspace's tenants row first.
GRANT SELECT, INSERT, DELETE ON notification_channels TO conduit_gateway;
GRANT UPDATE (name, events, enabled, recipients, updated_at) ON notification_channels TO conduit_gateway;
-- Delivered and failed rows are removed after a week by the dispatcher.
GRANT SELECT, INSERT, DELETE ON notification_outbox TO conduit_gateway;
GRANT UPDATE (attempts, next_attempt_at, lease_until, delivered_at, failed_at, last_status, last_error)
    ON notification_outbox TO conduit_gateway;
GRANT USAGE ON SEQUENCE notification_outbox_id_seq TO conduit_gateway;
GRANT SELECT, INSERT ON audit_poll_counts TO conduit_gateway;
GRANT UPDATE (repeats, last_at) ON audit_poll_counts TO conduit_gateway;
GRANT UPDATE (samples) ON audit_refusal_counts TO conduit_gateway;
GRANT UPDATE (audit_retention_days) ON workspace_settings TO conduit_gateway;
-- The gateway shows the last prune; only the owner writes them.
GRANT SELECT ON audit_prunes TO conduit_gateway;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION audit_events_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_events is append-only (% refused)', TG_OP
        USING ERRCODE = 'insufficient_privilege';
END;
$$;
REVOKE ALL ON audit_prunes FROM conduit_gateway;
REVOKE ALL ON SEQUENCE audit_prunes_id_seq FROM conduit_gateway;
DROP TABLE audit_prunes;
REVOKE UPDATE (audit_retention_days) ON workspace_settings FROM conduit_gateway;
ALTER TABLE workspace_settings DROP COLUMN audit_retention_days;
REVOKE UPDATE (samples) ON audit_refusal_counts FROM conduit_gateway;
CREATE OR REPLACE FUNCTION audit_refusal_counts_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.tenant_id, NEW.agent_id, NEW.tool_name, NEW.decision, NEW.window_start, NEW.first_audit_id)
       IS DISTINCT FROM
       (OLD.tenant_id, OLD.agent_id, OLD.tool_name, OLD.decision, OLD.window_start, OLD.first_audit_id)
       OR NEW.suppressed_count < OLD.suppressed_count THEN
        RAISE EXCEPTION 'audit_refusal_counts: only suppressed_count and last_at move, and the count only up'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NEW;
END;
$$;
ALTER TABLE audit_refusal_counts DROP COLUMN samples;
REVOKE ALL ON audit_poll_counts FROM conduit_gateway;
DROP TABLE audit_poll_counts;
DROP FUNCTION audit_poll_counts_guard();
REVOKE ALL ON notification_outbox FROM conduit_gateway;
REVOKE ALL ON SEQUENCE notification_outbox_id_seq FROM conduit_gateway;
DROP TABLE notification_outbox;
REVOKE ALL ON notification_channels FROM conduit_gateway;
DROP TABLE notification_channels;
REVOKE ALL ON approval_policies FROM conduit_gateway;
DROP TABLE approval_policies;
-- +goose StatementEnd
