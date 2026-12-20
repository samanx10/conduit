-- Core ingestion and retrieval schema.
--
-- This directory is the single owner of the schema (ADR-002): neither the Go
-- gateway nor the Python ingest worker creates or alters tables. Better Auth's
-- tables are owned by web/ and live in the same database.
--
-- Contracts both languages depend on (docs/GO-GATEWAY-PLAN.md):
--   * settings holds the embedding model, its dimension and the text-search
--     config. The worker embeds chunks with them; the gateway refuses to start
--     if its own config disagrees. A query embedded by a different model than
--     the corpus returns nonsense with no error, so this mismatch must be loud.
--   * a chunk's public id in citations is 'c_' || chunks.id.

-- +goose Up
-- +goose StatementBegin
CREATE EXTENSION IF NOT EXISTS vector;

-- Singleton: one row, enforced by the primary key check.
CREATE TABLE settings (
    id                 boolean     PRIMARY KEY DEFAULT true CHECK (id),
    embedding_model    text        NOT NULL,
    embedding_dim      integer     NOT NULL,
    text_search_config text        NOT NULL,
    updated_at         timestamptz NOT NULL DEFAULT now()
);

-- hashing-v1 is a deterministic lexical embedder implemented identically in Go
-- and Python (gateway/internal/embed, ingest/embed.py) and pinned by a shared
-- golden fixture. It needs no credentials, so ingestion, retrieval and the eval
-- suites run offline and in CI. Switching to a Vertex model is an UPDATE here
-- plus a re-embed; the gateway will refuse to start until its config matches.
INSERT INTO settings (embedding_model, embedding_dim, text_search_config)
VALUES ('hashing-v1', 768, 'english');

CREATE TABLE tenants (
    id         text        PRIMARY KEY,
    name       text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE documents (
    id          uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   text        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    title       text        NOT NULL,
    -- Where the bytes came from: a local path today, a bucket object later.
    source_uri  text        NOT NULL,
    mime        text        NOT NULL,
    -- Empty means every member of the tenant. A non-empty list is an allow-list
    -- of groups; the reader's groups must intersect it.
    acl         text[]      NOT NULL DEFAULT '{}',
    status      text        NOT NULL DEFAULT 'pending'
                            CHECK (status IN ('pending', 'ingesting', 'ready', 'failed')),
    page_count  integer,
    -- Quality report written by the worker: pages, empty pages, short chunks,
    -- near-duplicates. Bad extractions are visible before they become bad answers.
    quality     jsonb,
    error       text,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, source_uri)
);

CREATE INDEX documents_tenant_idx ON documents (tenant_id, created_at DESC);

-- The queue between the gateway (enqueues) and the Python worker (drains).
-- Claimed with FOR UPDATE SKIP LOCKED under a lease, so a dead worker's job
-- returns to the queue instead of being lost.
CREATE TABLE ingest_jobs (
    id          bigserial   PRIMARY KEY,
    document_id uuid        NOT NULL REFERENCES documents (id) ON DELETE CASCADE,
    status      text        NOT NULL DEFAULT 'queued'
                            CHECK (status IN ('queued', 'running', 'done', 'failed')),
    attempts    integer     NOT NULL DEFAULT 0,
    lease_until timestamptz,
    last_error  text,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

-- The claim query's index: queued jobs, plus running jobs whose lease expired.
CREATE INDEX ingest_jobs_claimable_idx ON ingest_jobs (status, lease_until, id);
-- One open job per document: re-uploading the same source can't queue it twice.
CREATE UNIQUE INDEX ingest_jobs_one_open_per_document_idx
    ON ingest_jobs (document_id)
    WHERE status IN ('queued', 'running');

CREATE TABLE chunks (
    id          bigserial   PRIMARY KEY,
    -- Denormalised from documents on purpose: the tenant filter is then a
    -- column on the table every search touches, with no join to forget.
    tenant_id   text        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    document_id uuid        NOT NULL REFERENCES documents (id) ON DELETE CASCADE,
    ord         integer     NOT NULL,
    text        text        NOT NULL,
    page        integer,
    section     text,
    acl         text[]      NOT NULL DEFAULT '{}',
    embedding   vector(768) NOT NULL,
    -- Must use the same config as settings.text_search_config; the gateway
    -- checks that at startup, because a silent mismatch halves recall.
    tsv         tsvector    GENERATED ALWAYS AS (to_tsvector('english', text)) STORED,
    created_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (document_id, ord)
);

CREATE INDEX chunks_embedding_idx ON chunks USING hnsw (embedding vector_cosine_ops);
CREATE INDEX chunks_tsv_idx ON chunks USING gin (tsv);
CREATE INDEX chunks_tenant_idx ON chunks (tenant_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE chunks;
DROP TABLE ingest_jobs;
DROP TABLE documents;
DROP TABLE tenants;
DROP TABLE settings;
-- +goose StatementEnd
