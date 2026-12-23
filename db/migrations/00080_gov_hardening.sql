-- Refused calls are summarised instead of logged one row each (CD-014, CD-026).
--
-- Allowed, held, decided and executed calls keep a full audit row each. A
-- refusal (DENIED, INVALID_ARGS, RATE_LIMITED) writes a full audit row only
-- for the first refusal per tenant, agent, tool and decision in a one-minute
-- window. Later refusals in that window only add one to suppressed_count on
-- this table's row for the window, so audit_events stays append-only: this
-- table is its mutable side, and each row points at the audit row it is
-- summarised into (GET /v1/audit returns it as suppressed_count).
--
-- The gateway writes both rows in one statement, the count row first, with the
-- audit row's id taken from its sequence. A new window and its audit row
-- commit together or not at all.
--
-- Growth: one row per key and window, created only together with its audit
-- row, so this table never has more rows than audit_events. tool_name is the
-- called tool, or '*' for a name the registry doesn't have: inventing tool
-- names does not open a window per name. Rows are kept, like the audit rows
-- they summarise.

-- +goose Up
-- +goose StatementBegin
CREATE TABLE audit_refusal_counts (
    tenant_id        text        NOT NULL,
    agent_id         uuid        NOT NULL,
    tool_name        text        NOT NULL,
    decision         text        NOT NULL CHECK (decision IN ('DENIED', 'INVALID_ARGS', 'RATE_LIMITED')),
    -- The start of the minute (UTC) the window covers.
    window_start     timestamptz NOT NULL,
    -- The window's one full audit row. No foreign key, like everything that
    -- points at audit_events.
    first_audit_id   bigint      NOT NULL UNIQUE,
    -- Refusals after the first one in this window, summarised into it.
    suppressed_count bigint      NOT NULL DEFAULT 0 CHECK (suppressed_count >= 0),
    last_at          timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, agent_id, tool_name, decision, window_start)
);

-- A count only goes up, and the row it belongs to never changes.
CREATE FUNCTION audit_refusal_counts_guard() RETURNS trigger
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

CREATE TRIGGER audit_refusal_counts_guard
    BEFORE UPDATE ON audit_refusal_counts
    FOR EACH ROW EXECUTE FUNCTION audit_refusal_counts_guard();
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE audit_refusal_counts;
DROP FUNCTION audit_refusal_counts_guard();
-- +goose StatementEnd
