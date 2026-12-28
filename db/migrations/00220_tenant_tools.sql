-- Tools a workspace owns (Phase 11, C1). Until now the registry was global:
-- tools.name was the primary key and every workspace saw the same rows. A
-- workspace will bring its own tools (imported from MCP servers, 00230), so a
-- tool now belongs to one workspace or, with tenant_id NULL, to all of them.
--
-- tools gains:
--   tenant_id      the owner; NULL is a built-in tool. A workspace tool's name
--                  always contains "__" (github__create_issue) and a built-in's
--                  never does, so neither can shadow the other and a name means
--                  one tool in any workspace.
--   kind           builtin (code in the gateway) or mcp (an upstream server).
--   upstream_name  what the upstream calls it.
--   spec_hash      sha256 of the definition a person reviewed.
--   review_state   new, ok, changed (the upstream changed it since) or removed
--                  (the upstream no longer has it: hidden and refused).
--                  Anything but ok makes the tool high risk, whatever risk says.
--   pending_spec   the upstream's new definition while it waits for a review;
--                  its spec_hash key is that definition's hash.
--
-- grants.tool_name no longer references tools (name), which is not unique any
-- more. Every query joins a grant to its tool by name and owner (store.ToolJoin),
-- so a grant can never reach another workspace's tool. Granting locks the tool
-- row, and whatever deletes a tool deletes its grants in the same transaction:
-- a leftover grant would come back to life with a later tool of the same name.
--
-- tool_calls.tool_spec_hash is the definition a held call was made against.
-- Approving one whose tool changed since is refused, so nobody approves one
-- definition and runs another. The pending index includes it: the same call
-- made after the change is a new call, not the old one that can't be approved.
--
-- The gateway gets no new privileges on tools here. The migration that adds
-- the importer grants what it writes.

-- +goose Up
ALTER TABLE grants DROP CONSTRAINT grants_tool_name_fkey;
ALTER TABLE tools
    DROP CONSTRAINT tools_pkey,
    ADD COLUMN id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    ADD COLUMN tenant_id     text        REFERENCES tenants (id) ON DELETE CASCADE,
    ADD COLUMN kind          text        NOT NULL DEFAULT 'builtin' CHECK (kind IN ('builtin', 'mcp')),
    ADD COLUMN title         text        CHECK (char_length(title) <= 200),
    ADD COLUMN upstream_name text        CHECK (char_length(upstream_name) BETWEEN 1 AND 128),
    ADD COLUMN spec_hash     text        CHECK (spec_hash ~ '^[0-9a-f]{64}$'),
    ADD COLUMN review_state  text        NOT NULL DEFAULT 'ok'
                                         CHECK (review_state IN ('new', 'ok', 'changed', 'removed')),
    ADD COLUMN pending_spec  jsonb       CHECK (pending_spec IS NULL OR (
                                             jsonb_typeof(pending_spec) = 'object'
                                             AND COALESCE(pending_spec ->> 'spec_hash', '') ~ '^[0-9a-f]{64}$')),
    ADD COLUMN updated_at    timestamptz NOT NULL DEFAULT now(),
    ADD CONSTRAINT tools_owner_name UNIQUE NULLS NOT DISTINCT (tenant_id, name),
    ADD CONSTRAINT tools_builtin_global CHECK ((kind = 'builtin') = (tenant_id IS NULL)),
    ADD CONSTRAINT tools_name_owner CHECK ((position('__' IN name) > 0) = (tenant_id IS NOT NULL)),
    ADD CONSTRAINT tools_upstream_spec CHECK (
        (kind = 'mcp' AND upstream_name IS NOT NULL AND spec_hash IS NOT NULL)
        OR (kind = 'builtin' AND upstream_name IS NULL AND spec_hash IS NULL
            AND pending_spec IS NULL AND review_state = 'ok'));

ALTER TABLE tool_calls ADD COLUMN tool_spec_hash text CHECK (tool_spec_hash ~ '^[0-9a-f]{64}$');
DROP INDEX tool_calls_pending_once;
CREATE UNIQUE INDEX tool_calls_pending_once
    ON tool_calls (tenant_id, agent_id, tool_name, args_hash, tool_spec_hash) NULLS NOT DISTINCT
    WHERE status = 'pending';

-- 00130's guard, with tool_spec_hash among the columns that never change.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION tool_calls_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'tool_calls rows are kept: DELETE refused'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF (NEW.id, NEW.seq, NEW.tenant_id, NEW.agent_id, NEW.tool_name, NEW.args, NEW.args_hash,
        NEW.trace_id, NEW.created_at, NEW.expires_at, NEW.trace_url, NEW.caller, NEW.idempotency_key,
        NEW.retry_of, NEW.tool_spec_hash)
       IS DISTINCT FROM
       (OLD.id, OLD.seq, OLD.tenant_id, OLD.agent_id, OLD.tool_name, OLD.args, OLD.args_hash,
        OLD.trace_id, OLD.created_at, OLD.expires_at, OLD.trace_url, OLD.caller, OLD.idempotency_key,
        OLD.retry_of, OLD.tool_spec_hash) THEN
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
-- +goose StatementEnd

-- +goose Down
-- 00130's guard again, before the column it names goes.
-- +goose StatementBegin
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
-- +goose StatementEnd
-- A pending call of a workspace tool can't run once the tool is gone, and two
-- of them may differ only in tool_spec_hash.
UPDATE tool_calls SET status = 'expired', decided_at = now(), reason = 'the tool was removed'
    WHERE status = 'pending' AND position('__' IN tool_name) > 0;
DROP INDEX tool_calls_pending_once;
CREATE UNIQUE INDEX tool_calls_pending_once ON tool_calls (tenant_id, agent_id, tool_name, args_hash)
    WHERE status = 'pending';
ALTER TABLE tool_calls DROP COLUMN tool_spec_hash;

DELETE FROM grants g WHERE NOT EXISTS (
    SELECT 1 FROM tools t WHERE t.name = g.tool_name AND t.tenant_id IS NULL);
DELETE FROM tools WHERE tenant_id IS NOT NULL;
ALTER TABLE tools
    DROP CONSTRAINT tools_upstream_spec,
    DROP CONSTRAINT tools_name_owner,
    DROP CONSTRAINT tools_builtin_global,
    DROP CONSTRAINT tools_owner_name,
    DROP COLUMN updated_at,
    DROP COLUMN pending_spec,
    DROP COLUMN review_state,
    DROP COLUMN spec_hash,
    DROP COLUMN upstream_name,
    DROP COLUMN title,
    DROP COLUMN kind,
    DROP COLUMN tenant_id,
    DROP COLUMN id,
    ADD CONSTRAINT tools_pkey PRIMARY KEY (name);
ALTER TABLE grants ADD CONSTRAINT grants_tool_name_fkey
    FOREIGN KEY (tool_name) REFERENCES tools (name) ON DELETE CASCADE;
