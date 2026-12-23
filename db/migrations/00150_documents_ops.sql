-- Documents you can find, retry, deduplicate and share, and a sample corpus
-- any workspace can load (Phase 8 W4: CUX-01, CBE-10, CBE-20, CPR-11, CPR-19).
--
-- documents.content_sha256 is the SHA-256 of the stored bytes, computed by the
-- gateway while it streams an upload. One tenant holds one copy of a file:
-- the partial unique index makes a second upload of the same bytes a
-- duplicate (the API answers 200 with the existing document) instead of a
-- second set of chunks crowding the top-k. Rows from before this migration
-- have no hash and never collide. created_by is the person who uploaded it.
--
-- ingest_jobs.kind says what a job does:
--   ingest       extract, chunk and embed one document (every job until now)
--   reingest     the same, asked for again by a person (Retry, Re-ingest)
--   sample_load  copy the bundled sample corpus into one tenant: the worker
--                inserts ordinary documents and ingest jobs for it, so the
--                sample goes through exactly the path an upload does
-- A sample_load job has no document, so document_id becomes nullable and the
-- job carries its tenant itself; every other kind still needs a document.
-- A tenant has at most one sample_load that has not failed, which is what
-- makes loading the sample idempotent; a failed one can be asked for again.
-- params is the job's input (the workspace's team slugs, for the sample's
-- ACLs), result its output (how many documents it queued).
--
-- document_deletions gains the deleted document's ACL and the deleter's
-- display name, so the "Deleted" list can show each row only to the people
-- who could see the document, and say who deleted it by name. Rows from
-- before this migration have no ACL (visible to the tenant), as their
-- documents mostly did. The gateway may now read the trace it writes.
--
-- The constraint names are fixed so a later migration (W5's reembed kind)
-- can drop and widen them.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE documents
    ADD COLUMN content_sha256 text
        CONSTRAINT documents_content_sha256_check CHECK (content_sha256 ~ '^[0-9a-f]{64}$'),
    ADD COLUMN created_by text;

CREATE UNIQUE INDEX documents_tenant_content_sha256_idx
    ON documents (tenant_id, content_sha256) WHERE content_sha256 IS NOT NULL;

-- The listing pages newest first by (created_at, id): a keyset, not OFFSET,
-- so page 10 of a 500-document tenant costs what page 1 does. This index
-- serves it and everything the old (tenant_id, created_at DESC) one did.
CREATE INDEX documents_tenant_page_idx ON documents (tenant_id, created_at DESC, id DESC);
DROP INDEX documents_tenant_idx;

ALTER TABLE ingest_jobs
    ALTER COLUMN document_id DROP NOT NULL,
    ADD COLUMN kind text NOT NULL DEFAULT 'ingest',
    ADD COLUMN tenant_id text REFERENCES tenants (id) ON DELETE CASCADE,
    ADD COLUMN requested_by text,
    ADD COLUMN params jsonb,
    ADD COLUMN result jsonb;

ALTER TABLE ingest_jobs
    ADD CONSTRAINT ingest_jobs_kind_check
        CHECK (kind IN ('ingest', 'reingest', 'sample_load')),
    ADD CONSTRAINT ingest_jobs_target_check
        CHECK (CASE WHEN kind = 'sample_load'
                    THEN document_id IS NULL AND tenant_id IS NOT NULL
                    ELSE document_id IS NOT NULL END);

CREATE UNIQUE INDEX ingest_jobs_one_sample_load_idx
    ON ingest_jobs (tenant_id) WHERE kind = 'sample_load' AND status <> 'failed';
-- A document's job history, newest first (the detail page, the listing's
-- latest-job lookup).
CREATE INDEX ingest_jobs_document_idx ON ingest_jobs (document_id, id DESC);
ALTER TABLE document_deletions
    ADD COLUMN acl text[] NOT NULL DEFAULT '{}',
    ADD COLUMN actor_name text NOT NULL DEFAULT '';
-- +goose StatementEnd

GRANT SELECT ON document_deletions TO conduit_gateway;

-- The gateway: re-ingest puts a document back to pending; the ACL editor
-- rewrites a document's and its chunks' allow-list in one transaction (it
-- locks the document's jobs first, like a delete, so it waits for an ingest
-- in flight instead of racing its chunk inserts).
GRANT UPDATE (status, error, acl, updated_at) ON documents TO conduit_gateway;
GRANT UPDATE (acl) ON chunks TO conduit_gateway;

-- The worker expands a sample_load into documents and jobs, records the
-- job's result, and gives the workspace the sample directory.
GRANT INSERT ON documents TO conduit_ingest;
GRANT INSERT ON ingest_jobs TO conduit_ingest;
GRANT USAGE ON SEQUENCE ingest_jobs_id_seq TO conduit_ingest;
GRANT UPDATE (result) ON ingest_jobs TO conduit_ingest;
GRANT EXECUTE ON FUNCTION seed_sample_directory(text) TO conduit_ingest;

-- +goose Down
-- +goose StatementBegin
REVOKE EXECUTE ON FUNCTION seed_sample_directory(text) FROM conduit_ingest;
REVOKE UPDATE (result) ON ingest_jobs FROM conduit_ingest;
REVOKE USAGE ON SEQUENCE ingest_jobs_id_seq FROM conduit_ingest;
REVOKE INSERT ON ingest_jobs FROM conduit_ingest;
REVOKE INSERT ON documents FROM conduit_ingest;
REVOKE UPDATE (acl) ON chunks FROM conduit_gateway;
REVOKE UPDATE (status, error, acl, updated_at) ON documents FROM conduit_gateway;
REVOKE SELECT ON document_deletions FROM conduit_gateway;

ALTER TABLE document_deletions DROP COLUMN actor_name, DROP COLUMN acl;
DROP INDEX ingest_jobs_document_idx;
DROP INDEX ingest_jobs_one_sample_load_idx;
-- Sample-load jobs have no document; they can't survive the NOT NULL.
DELETE FROM ingest_jobs WHERE document_id IS NULL;
ALTER TABLE ingest_jobs
    DROP CONSTRAINT ingest_jobs_target_check,
    DROP CONSTRAINT ingest_jobs_kind_check,
    DROP COLUMN result,
    DROP COLUMN params,
    DROP COLUMN requested_by,
    DROP COLUMN tenant_id,
    DROP COLUMN kind,
    ALTER COLUMN document_id SET NOT NULL;

CREATE INDEX documents_tenant_idx ON documents (tenant_id, created_at DESC);
DROP INDEX documents_tenant_page_idx;
DROP INDEX documents_tenant_content_sha256_idx;
ALTER TABLE documents
    DROP COLUMN created_by,
    DROP COLUMN content_sha256;
-- +goose StatementEnd
