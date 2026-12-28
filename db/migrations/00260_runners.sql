-- +goose Up
CREATE TABLE runners (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id text NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    agent_id uuid NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80),
    last_seen timestamptz,
    revoked_at timestamptz,
    UNIQUE (tenant_id, agent_id, name),
    UNIQUE (tenant_id, id)
);
GRANT SELECT, INSERT ON runners TO conduit_gateway;
GRANT UPDATE (last_seen, revoked_at) ON runners TO conduit_gateway;
-- Redis may recover a queued write after losing a later pop. The durable
-- claim prevents that recovered entry from running twice.
CREATE TABLE runner_claims (
    runner_id uuid NOT NULL REFERENCES runners(id) ON DELETE CASCADE,
    task_id text NOT NULL CHECK (task_id ~ '^[0-9a-f]{32}$'),
    claimed_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (runner_id,task_id)
);
CREATE INDEX runner_claims_age ON runner_claims (claimed_at);
GRANT SELECT, INSERT, DELETE ON runner_claims TO conduit_gateway;
ALTER TABLE mcp_upstreams
    ALTER COLUMN url DROP NOT NULL,
    ADD COLUMN transport text NOT NULL DEFAULT 'http',
    ADD COLUMN runner_id uuid,
    ADD FOREIGN KEY (tenant_id, runner_id) REFERENCES runners(tenant_id, id) ON DELETE CASCADE,
    ADD CONSTRAINT mcp_upstream_transport CHECK (
        (transport = 'http' AND runner_id IS NULL AND url IS NOT NULL)
        OR (transport = 'runner' AND runner_id IS NOT NULL AND url IS NULL AND auth_kind = 'none' AND managed_by IS NULL));
CREATE INDEX mcp_upstreams_runner ON mcp_upstreams (runner_id) WHERE runner_id IS NOT NULL;

-- +goose Down
DELETE FROM grants g USING tools t, mcp_upstreams u
WHERE t.upstream_id=u.id AND u.transport='runner' AND (g.tenant_id,g.tool_name)=(t.tenant_id,t.name);
DELETE FROM mcp_upstreams WHERE transport='runner';
ALTER TABLE mcp_upstreams
    DROP CONSTRAINT mcp_upstream_transport,
    DROP COLUMN runner_id,
    DROP COLUMN transport,
    ALTER COLUMN url SET NOT NULL;
DROP TABLE runner_claims, runners;
