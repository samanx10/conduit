-- Governed tool path: agents, the tool registry, grants and the audit log.
--
-- Every MCP tool call passes eight stages (authenticate, tenant scope, grant,
-- validate args, rate limit, risk gate, execute, audit). These tables are what
-- stages 1, 3, 4 and 8 read and write. The decision codes stored in
-- audit_events.decision are the cross-language contract (Go constants in
-- gateway/internal/pipeline, asserted as strings by the Python eval suites).

-- +goose Up
-- +goose StatementBegin

-- An agent is a machine client of one tenant. It authenticates with client
-- credentials (POST /oauth/token) and gets a short-lived Ed25519 JWT with
-- aud=conduit. The secret is shown once at creation and only its argon2id hash
-- is kept. Agents are revoked, never deleted, so audit rows keep their meaning.
-- tenant_id has no foreign key on purpose: a workspace created in the web app
-- is a token claim first and may not have a tenants row yet.
CREATE TABLE agents (
    id          uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   text        NOT NULL,
    name        text        NOT NULL CHECK (length(name) BETWEEN 1 AND 80),
    client_id   text        NOT NULL UNIQUE,
    secret_hash text        NOT NULL,
    created_by  text        NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    revoked_at  timestamptz
);

CREATE INDEX agents_tenant_idx ON agents (tenant_id, created_at DESC);

-- The tool registry. input_schema is compiled once at gateway startup (stage 4
-- validates every call against it). risk drives stage 6: high-risk calls are
-- held for a human from Phase 4; until then the gate allows everything.
CREATE TABLE tools (
    name         text        PRIMARY KEY CHECK (name ~ '^[a-z][a-z0-9_]{1,62}$'),
    description  text        NOT NULL,
    input_schema jsonb       NOT NULL,
    risk         text        NOT NULL CHECK (risk IN ('low', 'high')),
    enabled      boolean     NOT NULL DEFAULT true,
    created_at   timestamptz NOT NULL DEFAULT now()
);

-- A grant lets one agent call one tool. tenant_id is denormalised from the
-- agent so the grant check is a single indexed lookup with the tenant in it.
CREATE TABLE grants (
    id         bigserial   PRIMARY KEY,
    tenant_id  text        NOT NULL,
    agent_id   uuid        NOT NULL REFERENCES agents (id) ON DELETE CASCADE,
    tool_name  text        NOT NULL REFERENCES tools (name) ON DELETE CASCADE,
    created_by text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (agent_id, tool_name)
);

CREATE INDEX grants_tenant_idx ON grants (tenant_id, agent_id);

-- One row per tool call and per decision, allowed or not. Append-only: the
-- trigger below refuses UPDATE, DELETE and TRUNCATE, for every role including
-- the table owner, so the log cannot be edited by the service that writes it.
-- No foreign keys: an audit row outlives whatever it refers to.
CREATE TABLE audit_events (
    id          bigserial   PRIMARY KEY,
    tenant_id   text        NOT NULL,
    agent_id    uuid        NOT NULL,
    tool_name   text        NOT NULL,
    -- Redacted (secret-looking keys masked) and capped in size by the gateway.
    args        jsonb,
    decision    text        NOT NULL CHECK (decision IN (
                    'ALLOWED', 'DENIED', 'INVALID_ARGS', 'RATE_LIMITED',
                    'PENDING_APPROVAL', 'APPROVED', 'REJECTED', 'ERROR')),
    -- The stage that decided: authenticate, tenant, grant, validate,
    -- rate_limit, risk, execute.
    stage       text        NOT NULL,
    reason      text,
    error       text,
    -- From the MCP request's _meta.trace_id (or a W3C traceparent), so a
    -- harness's trace links to the audit row.
    trace_id    text,
    -- Microseconds per stage, e.g. {"authenticate": 412, "grant": 230, ...}.
    stage_us    jsonb       NOT NULL DEFAULT '{}',
    total_us    bigint      NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX audit_events_tenant_idx ON audit_events (tenant_id, id DESC);
CREATE INDEX audit_events_trace_idx ON audit_events (tenant_id, trace_id) WHERE trace_id IS NOT NULL;

CREATE FUNCTION audit_events_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_events is append-only (% refused)', TG_OP
        USING ERRCODE = 'insufficient_privilege';
END;
$$;

CREATE TRIGGER audit_events_no_update_delete
    BEFORE UPDATE OR DELETE ON audit_events
    FOR EACH ROW EXECUTE FUNCTION audit_events_append_only();

CREATE TRIGGER audit_events_no_truncate
    BEFORE TRUNCATE ON audit_events
    FOR EACH STATEMENT EXECUTE FUNCTION audit_events_append_only();

-- A mock company directory for the lookup_user tool. Read through a SQL
-- template under a read-only role (below), never with the gateway's own rights.
-- The globex rows carry the canary so the isolation suites can prove an acme
-- agent never sees them.
CREATE TABLE directory_users (
    tenant_id  text NOT NULL,
    email      text NOT NULL,
    name       text NOT NULL,
    department text NOT NULL,
    status     text NOT NULL CHECK (status IN ('active', 'suspended')),
    PRIMARY KEY (tenant_id, email)
);

INSERT INTO directory_users (tenant_id, email, name, department, status) VALUES
    ('acme', 'dana.lee@acme.example', 'Dana Lee', 'Finance', 'active'),
    ('acme', 'sam.ortiz@acme.example', 'Sam Ortiz', 'Engineering', 'active'),
    ('acme', 'priya.nair@acme.example', 'Priya Nair', 'Security', 'active'),
    ('acme', 'tom.berg@acme.example', 'Tom Berg', 'Sales', 'suspended'),
    ('globex', 'hank.scorpio@globex.example', 'Hank Scorpio GLOBEX-CANARY-7F3A', 'Executive GLOBEX-CANARY-7F3A', 'active'),
    ('globex', 'dana.lee@globex.example', 'Dana Lee GLOBEX-CANARY-7F3A', 'Finance GLOBEX-CANARY-7F3A', 'active');

-- The role lookup_user runs as: SELECT on the directory and nothing else.
-- Roles are cluster-wide, so create it only if another database has not.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'conduit_directory_reader') THEN
        CREATE ROLE conduit_directory_reader NOLOGIN;
    END IF;
END
$$;

GRANT USAGE ON SCHEMA public TO conduit_directory_reader;
GRANT SELECT ON directory_users TO conduit_directory_reader;
-- The gateway's login role must be a member to SET LOCAL ROLE into it.
GRANT conduit_directory_reader TO CURRENT_USER;

INSERT INTO tools (name, description, input_schema, risk) VALUES
    ('search_documents',
     'Search this workspace''s documents. Returns ranked passages, each with a citation id (c_<id>) for get_passage.',
     '{"type": "object",
       "properties": {
         "query": {"type": "string", "minLength": 1, "maxLength": 500},
         "limit": {"type": "integer", "minimum": 1, "maximum": 20}
       },
       "required": ["query"],
       "additionalProperties": false}',
     'low'),
    ('get_passage',
     'Fetch one passage by its citation id (c_<id>), with the document it came from.',
     '{"type": "object",
       "properties": {
         "chunk_id": {"type": "string", "pattern": "^c_[0-9]{1,18}$"}
       },
       "required": ["chunk_id"],
       "additionalProperties": false}',
     'low'),
    ('lookup_user',
     'Look up a person in this workspace''s directory by email: name, department and account status.',
     '{"type": "object",
       "properties": {
         "email": {"type": "string", "minLength": 3, "maxLength": 254, "pattern": "^[^@\\s]+@[^@\\s]+$"}
       },
       "required": ["email"],
       "additionalProperties": false}',
     'low');
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE audit_events;
DROP FUNCTION audit_events_append_only();
DROP TABLE grants;
DROP TABLE tools;
DROP TABLE agents;
REVOKE ALL ON directory_users FROM conduit_directory_reader;
DROP TABLE directory_users;
-- The role is left in place: it is cluster-wide and another database may use it.
REVOKE USAGE ON SCHEMA public FROM conduit_directory_reader;
-- +goose StatementEnd
