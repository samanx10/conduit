-- Document deletion, upload quotas and a fair ingest queue (audit CD-015, CD-016).
--
-- documents.size_bytes is what an upload stored. The per-tenant quota sums it
-- (and counts rows) under a lock on the tenant's row, so deleting a document
-- frees its share at once and two concurrent uploads can't both slip under the
-- cap. Seeded documents are measured by ingest.seed; rows from before this
-- migration count as 0 bytes.
--
-- document_deletions is the trace of who deleted what and when. It is not
-- audit_events: that table is the log of agents' tool calls (agent_id, stage
-- and per-stage latency are NOT NULL, the decision is one of the contract
-- codes), and a person deleting a file is none of those. It is append-only in
-- the same way, and it keeps the title, never the text.
--
-- storage_deletions is an outbox for the stored bytes. The row is written in
-- the transaction that deletes the document, so a crash or a storage outage
-- after the commit leaves a row to retry instead of an orphaned file; the
-- gateway removes the row once the object is gone. not_before is both the
-- backoff and a short lease, so two gateway instances never retry one row at
-- the same moment.
--
-- ingest_tenant_turns records when the worker last claimed a job for each
-- tenant. The claim prefers the tenant with the fewest running jobs, then the
-- one served longest ago, so one workspace's backlog can't hold up the rest.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE documents
    ADD COLUMN size_bytes bigint NOT NULL DEFAULT 0 CHECK (size_bytes >= 0);

CREATE TABLE document_deletions (
    id          bigserial   PRIMARY KEY,
    -- No foreign keys: the trace outlives the document and the tenant row.
    tenant_id   text        NOT NULL,
    document_id uuid        NOT NULL,
    title       text        NOT NULL,
    mime        text        NOT NULL,
    size_bytes  bigint      NOT NULL,
    chunks      integer     NOT NULL,
    -- The person who deleted it: the human token's subject.
    actor       text        NOT NULL,
    deleted_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX document_deletions_tenant_idx ON document_deletions (tenant_id, id DESC);

CREATE FUNCTION document_deletions_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'document_deletions is append-only (% refused)', TG_OP
        USING ERRCODE = 'insufficient_privilege';
END;
$$;

CREATE TRIGGER document_deletions_no_update_delete
    BEFORE UPDATE OR DELETE ON document_deletions
    FOR EACH ROW EXECUTE FUNCTION document_deletions_append_only();
CREATE TRIGGER document_deletions_no_truncate
    BEFORE TRUNCATE ON document_deletions
    FOR EACH STATEMENT EXECUTE FUNCTION document_deletions_append_only();

CREATE TABLE storage_deletions (
    id          bigserial   PRIMARY KEY,
    tenant_id   text        NOT NULL,
    source_uri  text        NOT NULL,
    attempts    integer     NOT NULL DEFAULT 0,
    last_error  text,
    not_before  timestamptz NOT NULL DEFAULT now(),
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX storage_deletions_due_idx ON storage_deletions (not_before, id);

CREATE TABLE ingest_tenant_turns (
    tenant_id       text        PRIMARY KEY REFERENCES tenants (id) ON DELETE CASCADE,
    last_claimed_at timestamptz NOT NULL
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE ingest_tenant_turns;
DROP TABLE storage_deletions;
DROP TABLE document_deletions;
DROP FUNCTION document_deletions_append_only();
ALTER TABLE documents DROP COLUMN size_bytes;
-- +goose StatementEnd
