-- Indexes for the audit page's filters (Phase 8, W3; audit finding CBE-18).
--
-- Filtering a busy workspace's log by agent, decision or tool walked the
-- tenant's whole (tenant_id, id DESC) index. Each filter gets its own, in the
-- same newest-first order the page reads. CONCURRENTLY, so a migration on a
-- live database does not block the inserts every tool call makes; that is why
-- this file runs outside a transaction.

-- +goose NO TRANSACTION
-- +goose Up
CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_events_agent_idx ON audit_events (tenant_id, agent_id, id DESC);
CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_events_decision_idx ON audit_events (tenant_id, decision, id DESC);
CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_events_tool_idx ON audit_events (tenant_id, tool_name, id DESC);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS audit_events_tool_idx;
DROP INDEX CONCURRENTLY IF EXISTS audit_events_decision_idx;
DROP INDEX CONCURRENTLY IF EXISTS audit_events_agent_idx;
