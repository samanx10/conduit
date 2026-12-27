-- Config as code (Phase 10, ADR-011): a workspace's agents and approval
-- policies can be kept in a file (conduit.yaml) and applied with
-- POST /v1/config/apply. The dashboard keeps working; a resource the file
-- manages carries a marker, and edits made in the dashboard show as drift
-- until the next apply puts the file's values back.
--
-- agents gains:
--   config_key   the agent's key in the file (triage-bot). Unique per
--                workspace among agents that are not revoked: a revoked agent
--                keeps its key for the record and frees it for a new one.
--   managed_by   the marker, null for an agent the dashboard owns:
--                {"key", "source": {"repo", "path", "commit", "dirty"},
--                 "applied_at", "applied_by", "spec"}, where spec is the
--                canonical name, description, grants and groups as last
--                applied. Drift is computed at read time against it.
--
-- approval_policies gains managed_by, the same marker with the policy's spec
-- (tool, agent key, mode, ttl_seconds, require_distinct_from_creator). A
-- policy's identity is (tool, agent), which the table already keeps unique.
--
-- The two agent columns are set and cleared together, by an apply or by
-- "Stop managing in code" (DELETE /v1/agents/{id}/managed).

-- +goose Up
ALTER TABLE agents
    ADD COLUMN config_key text CHECK (config_key ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    ADD COLUMN managed_by jsonb CHECK (managed_by IS NULL OR jsonb_typeof(managed_by) = 'object'),
    ADD CONSTRAINT agents_managed_pair CHECK ((config_key IS NULL) = (managed_by IS NULL));

CREATE UNIQUE INDEX agents_config_key_idx ON agents (tenant_id, config_key)
    WHERE config_key IS NOT NULL AND revoked_at IS NULL;

ALTER TABLE approval_policies
    ADD COLUMN managed_by jsonb CHECK (managed_by IS NULL OR jsonb_typeof(managed_by) = 'object');

GRANT UPDATE (config_key, managed_by) ON agents TO conduit_gateway;
GRANT UPDATE (managed_by) ON approval_policies TO conduit_gateway;

-- +goose Down
REVOKE UPDATE (managed_by) ON approval_policies FROM conduit_gateway;
REVOKE UPDATE (config_key, managed_by) ON agents FROM conduit_gateway;
ALTER TABLE approval_policies DROP COLUMN managed_by;
DROP INDEX agents_config_key_idx;
ALTER TABLE agents
    DROP CONSTRAINT agents_managed_pair,
    DROP COLUMN managed_by,
    DROP COLUMN config_key;
