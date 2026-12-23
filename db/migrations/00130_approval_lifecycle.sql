-- Every held call ends in a state that says what happened (Phase 8, W3;
-- audit findings CPR-18, CBE-08, CUX-10, XDX-05, XDX-07).
--
-- New tool_calls states:
--   executing          an approved call whose tool is running now. Stamped
--                      right before the run; the run's result moves it back
--                      to approved with executed_at set (what agents already
--                      read as "approved and ran").
--   execution_unknown  approved, but the gateway stopped before it recorded
--                      a result (a crash or kill mid-run). Terminal: the tool
--                      may or may not have acted, so nothing retries it. A
--                      person can re-request it as a new held call.
--   withdrawn          the agent that made the call took it back
--                      (withdraw_call) before anyone decided.
--
-- The status machine is now:
--   pending > approved | rejected | expired | withdrawn
--   approved > executing > approved (with executed_at)
--   approved | executing > execution_unknown
--
-- Also stored, set once: the decider's display name and email (from the
-- human token at decide time), when the run started, the caller's trace URL
-- and identity from the MCP request _meta (contract K3), an optional
-- idempotency key, and which call a re-request repeats. Audit rows gain
-- EXPIRED and WITHDRAWN decisions, the actor's display name, and the trace
-- URL and caller.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE tool_calls
    ADD COLUMN decided_by_name      text CHECK (char_length(decided_by_name) <= 200),
    ADD COLUMN decided_by_email     text CHECK (char_length(decided_by_email) <= 200),
    ADD COLUMN execution_started_at timestamptz,
    ADD COLUMN trace_url            text CHECK (char_length(trace_url) <= 2048 AND trace_url ~ '^https?://'),
    ADD COLUMN caller               jsonb CHECK (jsonb_typeof(caller) = 'object' AND octet_length(caller::text) <= 1024),
    ADD COLUMN idempotency_key      text CHECK (char_length(idempotency_key) BETWEEN 1 AND 200),
    ADD COLUMN retry_of             uuid;

ALTER TABLE tool_calls DROP CONSTRAINT tool_calls_status_check;
ALTER TABLE tool_calls ADD CONSTRAINT tool_calls_status_check CHECK (status IN (
    'pending', 'approved', 'rejected', 'expired', 'withdrawn', 'executing', 'execution_unknown'));
-- A person decided every approved call, whatever happened when it ran.
ALTER TABLE tool_calls DROP CONSTRAINT tool_calls_check2;
ALTER TABLE tool_calls ADD CONSTRAINT tool_calls_decided_by_check CHECK (
    (status IN ('approved', 'rejected', 'executing', 'execution_unknown')) = (decided_by IS NOT NULL));
ALTER TABLE tool_calls ADD CONSTRAINT tool_calls_started_check CHECK (
    status <> 'executing' OR execution_started_at IS NOT NULL);

-- One call per agent and idempotency key, whatever its state: a resumed run
-- that sends the same key gets the same call back instead of a new hold.
CREATE UNIQUE INDEX tool_calls_idempotency ON tool_calls (tenant_id, agent_id, idempotency_key)
    WHERE idempotency_key IS NOT NULL;
-- The background expirer's scan, and the sweeper's.
CREATE INDEX tool_calls_due_idx ON tool_calls (expires_at) WHERE status = 'pending';
CREATE INDEX tool_calls_running_idx ON tool_calls (decided_at)
    WHERE status IN ('approved', 'executing') AND executed_at IS NULL;
-- A call's re-requests (get_call_status reports the newest as retried_as).
CREATE INDEX tool_calls_retry_idx ON tool_calls (retry_of) WHERE retry_of IS NOT NULL;

DROP TRIGGER tool_calls_status_transition ON tool_calls;
CREATE TRIGGER tool_calls_status_transition
    BEFORE UPDATE OF status ON tool_calls
    FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status)
    EXECUTE FUNCTION enforce_status_transition(
        'pending>approved', 'pending>rejected', 'pending>expired', 'pending>withdrawn',
        'approved>executing', 'executing>approved',
        'approved>execution_unknown', 'executing>execution_unknown');

CREATE OR REPLACE FUNCTION tool_calls_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'tool_calls rows are kept: DELETE refused'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF (NEW.id, NEW.seq, NEW.tenant_id, NEW.agent_id, NEW.tool_name, NEW.args, NEW.args_hash,
        NEW.trace_id, NEW.created_at, NEW.expires_at, NEW.trace_url, NEW.caller, NEW.idempotency_key,
        NEW.retry_of)
       IS DISTINCT FROM
       (OLD.id, OLD.seq, OLD.tenant_id, OLD.agent_id, OLD.tool_name, OLD.args, OLD.args_hash,
        OLD.trace_id, OLD.created_at, OLD.expires_at, OLD.trace_url, OLD.caller, OLD.idempotency_key,
        OLD.retry_of) THEN
        RAISE EXCEPTION 'tool_calls: the held call itself is immutable'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF OLD.requested_audit_id IS NOT NULL
       AND NEW.requested_audit_id IS DISTINCT FROM OLD.requested_audit_id THEN
        RAISE EXCEPTION 'tool_calls: requested_audit_id is set once'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    -- The decision is written once. The status still moves after it, along
    -- the execution states only (the transition trigger lists them).
    IF OLD.status <> 'pending'
       AND (NEW.decided_by, NEW.decided_at, NEW.reason, NEW.decided_by_name, NEW.decided_by_email)
           IS DISTINCT FROM (OLD.decided_by, OLD.decided_at, OLD.reason, OLD.decided_by_name, OLD.decided_by_email) THEN
        RAISE EXCEPTION 'tool_calls: a % call is decided', OLD.status
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF OLD.execution_started_at IS NOT NULL
       AND NEW.execution_started_at IS DISTINCT FROM OLD.execution_started_at THEN
        RAISE EXCEPTION 'tool_calls: execution_started_at is set once'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF OLD.executed_at IS NOT NULL
       AND (NEW.executed_at, NEW.result, NEW.error)
           IS DISTINCT FROM (OLD.executed_at, OLD.result, OLD.error) THEN
        RAISE EXCEPTION 'tool_calls: the execution is recorded once'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    -- A call that already ran (or was stopped) never starts again, and the
    -- run's end always records when it ended.
    IF OLD.status = 'approved' AND NEW.status = 'executing' AND OLD.executed_at IS NOT NULL THEN
        RAISE EXCEPTION 'tool_calls: an executed call does not run again'
            USING ERRCODE = 'check_violation';
    END IF;
    IF OLD.status = 'executing' AND NEW.status = 'approved' AND NEW.executed_at IS NULL THEN
        RAISE EXCEPTION 'tool_calls: a run ends with executed_at'
            USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.status = 'execution_unknown' AND NEW.executed_at IS NOT NULL THEN
        RAISE EXCEPTION 'tool_calls: a recorded run is not unknown'
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;

ALTER TABLE audit_events DROP CONSTRAINT audit_events_decision_check;
ALTER TABLE audit_events ADD CONSTRAINT audit_events_decision_check CHECK (decision IN (
    'ALLOWED', 'DENIED', 'INVALID_ARGS', 'RATE_LIMITED',
    'PENDING_APPROVAL', 'APPROVED', 'REJECTED', 'EXPIRED', 'WITHDRAWN', 'ERROR'));
ALTER TABLE audit_events
    ADD COLUMN actor_name text CHECK (char_length(actor_name) <= 200),
    ADD COLUMN trace_url  text CHECK (char_length(trace_url) <= 2048),
    ADD COLUMN caller     jsonb;
-- +goose StatementEnd

GRANT UPDATE (execution_started_at, decided_by_name, decided_by_email) ON tool_calls TO conduit_gateway;

-- +goose Down
-- +goose StatementBegin
REVOKE UPDATE (execution_started_at, decided_by_name, decided_by_email) ON tool_calls FROM conduit_gateway;
ALTER TABLE audit_events DROP COLUMN caller, DROP COLUMN trace_url, DROP COLUMN actor_name;
ALTER TABLE audit_events DROP CONSTRAINT audit_events_decision_check;
ALTER TABLE audit_events ADD CONSTRAINT audit_events_decision_check CHECK (decision IN (
    'ALLOWED', 'DENIED', 'INVALID_ARGS', 'RATE_LIMITED',
    'PENDING_APPROVAL', 'APPROVED', 'REJECTED', 'ERROR')) NOT VALID;

CREATE OR REPLACE FUNCTION tool_calls_guard() RETURNS trigger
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

DROP TRIGGER tool_calls_status_transition ON tool_calls;
CREATE TRIGGER tool_calls_status_transition
    BEFORE UPDATE OF status ON tool_calls
    FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status)
    EXECUTE FUNCTION enforce_status_transition(
        'pending>approved', 'pending>rejected', 'pending>expired');
DROP INDEX tool_calls_retry_idx;
DROP INDEX tool_calls_running_idx;
DROP INDEX tool_calls_due_idx;
DROP INDEX tool_calls_idempotency;
-- Rows in the new states can't go back into the old CHECK: the constraints
-- are restored NOT VALID, so the Down migration still runs on a used database.
ALTER TABLE tool_calls DROP CONSTRAINT tool_calls_started_check;
ALTER TABLE tool_calls DROP CONSTRAINT tool_calls_decided_by_check;
ALTER TABLE tool_calls ADD CONSTRAINT tool_calls_check2 CHECK (
    (status IN ('approved', 'rejected')) = (decided_by IS NOT NULL)) NOT VALID;
ALTER TABLE tool_calls DROP CONSTRAINT tool_calls_status_check;
ALTER TABLE tool_calls ADD CONSTRAINT tool_calls_status_check CHECK (
    status IN ('pending', 'approved', 'rejected', 'expired')) NOT VALID;
ALTER TABLE tool_calls
    DROP COLUMN retry_of, DROP COLUMN idempotency_key, DROP COLUMN caller, DROP COLUMN trace_url,
    DROP COLUMN execution_started_at, DROP COLUMN decided_by_email, DROP COLUMN decided_by_name;
-- +goose StatementEnd
