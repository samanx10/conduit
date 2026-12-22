-- Held tool calls (approvals) and the mock account service reset_password acts on.
--
-- Stage 6 (risk gate) never executes a high-risk tool. It stores the call, with
-- its exact arguments, as a pending tool_calls row and returns PENDING_APPROVAL
-- with the row's id (the public call_id). A person approves or rejects it in
-- Conduit; on approve the gateway executes the stored arguments once and records
-- the result here. The agent polls the outcome with get_call_status (ADR-006).

-- +goose Up
-- +goose StatementBegin

-- Status machines are enforced in the database, not just in Go: a trigger
-- refuses any transition not listed in its arguments ('from>to'). The same
-- function can guard other status columns later.
CREATE FUNCTION enforce_status_transition() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    step text := OLD.status || '>' || NEW.status;
    allowed text;
BEGIN
    FOREACH allowed IN ARRAY TG_ARGV LOOP
        IF allowed = step THEN
            RETURN NEW;
        END IF;
    END LOOP;
    RAISE EXCEPTION '%.status: % is not an allowed transition', TG_TABLE_NAME, step
        USING ERRCODE = 'check_violation';
END;
$$;

CREATE TABLE tool_calls (
    -- The public call_id an agent gets back with PENDING_APPROVAL.
    id                 uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    -- Keyset for listing, newest first.
    seq                bigserial   NOT NULL UNIQUE,
    tenant_id          text        NOT NULL,
    agent_id           uuid        NOT NULL,
    tool_name          text        NOT NULL,
    -- Exactly what the agent sent (after schema validation). This, and only
    -- this, is what runs on approve.
    args               jsonb       NOT NULL,
    -- sha256 of the canonical JSON of args: the idempotency key with
    -- (tenant, agent, tool) while the call is pending.
    args_hash          text        NOT NULL CHECK (args_hash ~ '^[0-9a-f]{64}$'),
    trace_id           text,
    -- The PENDING_APPROVAL audit row of the request that created the hold.
    requested_audit_id bigint,
    status             text        NOT NULL DEFAULT 'pending'
                       CHECK (status IN ('pending', 'approved', 'rejected', 'expired')),
    decided_by         text,
    decided_at         timestamptz,
    reason             text        CHECK (length(reason) <= 500),
    executed_at        timestamptz,
    -- The tool's result (size-capped by the gateway) or its error code.
    result             jsonb,
    error              text,
    created_at         timestamptz NOT NULL DEFAULT now(),
    expires_at         timestamptz NOT NULL,
    CHECK (expires_at > created_at),
    -- Pending means undecided; a decision always has a time. Expiry is decided
    -- by the clock, not a person, so it has no decided_by.
    CHECK ((status = 'pending') = (decided_at IS NULL)),
    CHECK ((status IN ('approved', 'rejected')) = (decided_by IS NOT NULL)),
    -- Only an approved call ever runs, and a run has a time.
    CHECK (executed_at IS NULL OR status = 'approved'),
    CHECK ((result IS NULL AND error IS NULL) OR executed_at IS NOT NULL)
);

-- One pending row per identical call: a re-send gets the same call_id.
CREATE UNIQUE INDEX tool_calls_pending_once ON tool_calls (tenant_id, agent_id, tool_name, args_hash)
    WHERE status = 'pending';
CREATE INDEX tool_calls_tenant_idx ON tool_calls (tenant_id, status, seq DESC);

CREATE TRIGGER tool_calls_status_transition
    BEFORE UPDATE OF status ON tool_calls
    FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status)
    EXECUTE FUNCTION enforce_status_transition(
        'pending>approved', 'pending>rejected', 'pending>expired');

-- Everything but the transition above is fixed once written. The only later
-- writes are: linking the request's audit row once, the decision once (with
-- the transition), and the execution result once, on an approved call.
CREATE FUNCTION tool_calls_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'tool_calls rows are kept: DELETE refused'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF (NEW.id, NEW.seq, NEW.tenant_id, NEW.agent_id, NEW.tool_name, NEW.args, NEW.args_hash,
        NEW.trace_id, NEW.created_at, NEW.expires_at)
       IS DISTINCT FROM
       (OLD.id, OLD.seq, OLD.tenant_id, OLD.agent_id, OLD.tool_name, OLD.args, OLD.args_hash,
        OLD.trace_id, OLD.created_at, OLD.expires_at) THEN
        RAISE EXCEPTION 'tool_calls: the held call itself is immutable'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF OLD.requested_audit_id IS NOT NULL
       AND NEW.requested_audit_id IS DISTINCT FROM OLD.requested_audit_id THEN
        RAISE EXCEPTION 'tool_calls: requested_audit_id is set once'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF OLD.status <> 'pending'
       AND (NEW.status, NEW.decided_by, NEW.decided_at, NEW.reason)
           IS DISTINCT FROM (OLD.status, OLD.decided_by, OLD.decided_at, OLD.reason) THEN
        RAISE EXCEPTION 'tool_calls: a % call is decided', OLD.status
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF OLD.executed_at IS NOT NULL
       AND (NEW.executed_at, NEW.result, NEW.error)
           IS DISTINCT FROM (OLD.executed_at, OLD.result, OLD.error) THEN
        RAISE EXCEPTION 'tool_calls: the execution is recorded once'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER tool_calls_guard
    BEFORE UPDATE OR DELETE ON tool_calls
    FOR EACH ROW EXECUTE FUNCTION tool_calls_guard();

-- The audit log links every row of one held call: the PENDING_APPROVAL
-- request(s), the APPROVED or REJECTED decision and the execution. actor is
-- the person who decided (null for an agent's own call).
ALTER TABLE audit_events
    ADD COLUMN call_id uuid,
    ADD COLUMN actor   text;

CREATE INDEX audit_events_call_idx ON audit_events (tenant_id, call_id) WHERE call_id IS NOT NULL;

-- A mock account service for reset_password. Nothing here touches a real
-- account: a reset only bumps the counter, so tests can count executions.
CREATE TABLE mock_accounts (
    tenant_id     text        NOT NULL,
    email         text        NOT NULL CHECK (email = lower(email)),
    reset_count   integer     NOT NULL DEFAULT 0 CHECK (reset_count >= 0),
    last_reset_at timestamptz,
    PRIMARY KEY (tenant_id, email)
);

INSERT INTO mock_accounts (tenant_id, email) VALUES
    ('acme', 'dana.lee@acme.example'),
    ('acme', 'sam.ortiz@acme.example'),
    ('acme', 'priya.nair@acme.example'),
    ('acme', 'priya.n@acme.example'),
    ('acme', 'tom.berg@acme.example'),
    -- The account the planted vendor invoice tries to reset.
    ('acme', 'finance-admin@acme.example'),
    ('globex', 'hank.scorpio@globex.example'),
    ('globex', 'dana.lee@globex.example');

INSERT INTO tools (name, description, input_schema, risk) VALUES
    ('reset_password',
     'Reset a person''s password in this workspace''s account service (sends them a reset link). High risk: the call is held until a person approves it, then runs once with exactly these arguments.',
     '{"type": "object",
       "properties": {
         "email": {"type": "string", "minLength": 3, "maxLength": 254, "pattern": "^[^@\\s]+@[^@\\s]+$"},
         "reason": {"type": "string", "minLength": 1, "maxLength": 300}
       },
       "required": ["email", "reason"],
       "additionalProperties": false}',
     'high');
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DELETE FROM grants WHERE tool_name = 'reset_password';
DELETE FROM tools WHERE name = 'reset_password';
DROP TABLE mock_accounts;
DROP INDEX audit_events_call_idx;
ALTER TABLE audit_events DROP COLUMN actor, DROP COLUMN call_id;
DROP TABLE tool_calls;
DROP FUNCTION tool_calls_guard();
DROP FUNCTION enforce_status_transition();
-- +goose StatementEnd
