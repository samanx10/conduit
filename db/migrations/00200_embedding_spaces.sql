-- Embedding spaces: more than one embeddings model side by side (Phase 8 W5,
-- ADR-009; audit findings CPR-22, CBE-04).
--
-- An embedding space is one model at one width, with the prefixes it expects
-- and the answer gate measured for it. Vectors from two spaces are never
-- compared: every space has its own partial HNSW index, and a search reads
-- exactly one space, the tenant's.
--
--   0 hashing-v1   the lexical hashing embedder, in-process in Go and Python
--                  (ADR-003). Deterministic: the default for tests and for a
--                  deployment that runs no embedder.
--   1 leaf-ir-768  MongoDB/mdbr-leaf-ir, served by the local embedder sidecar
--                  (embedder/). The pinned revision is part of the model name,
--                  and the sidecar refuses any other.
--   2 openai-768   a workspace's own OpenAI-compatible provider (BYOK) asked
--                  for 768 dimensions. Which model is per workspace.
--   3 gemini-768   a workspace's own Gemini key, outputDimensionality 768.
--
-- min_evidence_score and min_coverage are the answer gate (answer.Supported)
-- for that space; calibration says how they were measured
-- (evals/retrieval/calibrate.py). The BYOK rows are placeholders until someone
-- measures them with a real key, which CI never does.
--
-- chunk_embeddings holds every vector, keyed by (chunk, space). chunks.embedding
-- is no longer written by the worker and becomes nullable; 00210 drops it once
-- every writer has moved. Until then the compat trigger copies a vector written
-- the old way (test fixtures, a worker from before this migration) into space 0,
-- so nothing that still writes chunks.embedding goes missing from search.
--
-- A tenant searches tenants.embedding_space, or settings.default_space when it
-- is NULL. Switching a tenant to another space sets embedding_space_next and
-- queues one reembed_jobs row per document; the worker writes the new space
-- (new uploads go to both meanwhile), and the last job to finish flips the
-- tenant in one transaction. Search stays on the old space until then.
--
-- reembed_jobs is its own queue rather than a kind of ingest_jobs (ADR-009):
-- a re-embed must not touch the document's status (an ingest job marks it
-- 'ingesting', which hides it from search) and must not take the document's
-- one open ingest job slot, so a re-upload during a re-embed still queues.
--
-- tenant_embedding_keys is a workspace's BYOK embeddings provider: one row,
-- the key sealed like tenant_model_keys (AES-256-GCM under CONDUIT_SECRETS_KEY)
-- but bound to 'embedding:' || tenant_id, so an answer key copied into this
-- table, or this key into that one, fails to open.

-- +goose Up
-- +goose StatementBegin
CREATE TABLE embedding_spaces (
    id                 smallint    PRIMARY KEY CHECK (id >= 0),
    name               text        NOT NULL UNIQUE CHECK (name ~ '^[a-z0-9][a-z0-9.-]*$'),
    provider           text        NOT NULL CHECK (provider IN ('hashing', 'local', 'openai', 'gemini')),
    -- What the provider is asked for. For BYOK spaces it is the default; the
    -- workspace's own row (tenant_embedding_keys.model) wins.
    model              text        NOT NULL,
    -- Asymmetric spaces only: the encoder for documents, NULL = model.
    doc_model          text,
    dim                integer     NOT NULL CHECK (dim = 768),
    query_prefix       text        NOT NULL DEFAULT '',
    doc_prefix         text        NOT NULL DEFAULT '',
    min_evidence_score real        NOT NULL CHECK (min_evidence_score > 0 AND min_evidence_score <= 1),
    -- Above 1 turns the coverage half of the gate off.
    min_coverage       real        NOT NULL DEFAULT 0.5 CHECK (min_coverage > 0),
    calibration        jsonb       CHECK (calibration IS NULL OR jsonb_typeof(calibration) = 'object'),
    -- The canary text's vector (contracts/embedding-*.json), written on first
    -- use. The gateway compares the running embedder against it at start.
    fingerprint        halfvec(768),
    created_at         timestamptz NOT NULL DEFAULT now()
);

INSERT INTO embedding_spaces
    (id, name, provider, model, dim, query_prefix, min_evidence_score, min_coverage, calibration)
VALUES
    -- Kept at the phase 2 values so EMBEDDER=none behaves as before. The
    -- phase 8 rule would give 0.41 / 0.7 here and refuse 24 of 32 answerable
    -- questions (evals/retrieval/results.md).
    (0, 'hashing-v1', 'hashing', 'hashing-v1', 768, '', 0.30, 0.5,
     '{"method": "hand-set on the 30-question eval (phase 2)",
       "phase8_rule": {"min_score": 0.41, "min_coverage": 0.7, "false_refusals": 24,
                       "questions": {"answerable": 32, "unanswerable": 18}}}'),
    -- Calibrated by evals/retrieval/calibrate.py on the 50-question eval
    -- (ADR-009): the lowest score refusing every unanswerable question with a
    -- 0.02 margin, in-sample.
    (1, 'leaf-ir-768', 'local', 'MongoDB/mdbr-leaf-ir@4262131b32c3182bd06e67e92ae69d7bd66e0c5c', 768,
     'Represent this sentence for searching relevant passages: ', 0.47, 0.7,
     '{"method": "evals/retrieval/calibrate.py: lowest min_score refusing every unanswerable question with a 0.02 margin, in-sample",
       "date": "2026-12-24", "questions": {"answerable": 32, "unanswerable": 18},
       "false_refusals": 15, "unanswerable_refused": 18}'),
    (2, 'openai-768', 'openai', 'text-embedding-3-small', 768, '', 0.35, 0.5,
     '{"method": "placeholder: not measured (BYOK, no key in CI)"}'),
    (3, 'gemini-768', 'gemini', 'gemini-embedding-001', 768, '', 0.55, 0.5,
     '{"method": "placeholder: not measured (BYOK, no key in CI)"}');

CREATE TABLE chunk_embeddings (
    chunk_id  bigint       NOT NULL REFERENCES chunks (id) ON DELETE CASCADE,
    space     smallint     NOT NULL REFERENCES embedding_spaces (id),
    -- Denormalised like chunks.tenant_id: the vector query filters on it
    -- without a join, and a re-embed counts and deletes a tenant's rows by it.
    tenant_id text         NOT NULL,
    embedding halfvec(768) NOT NULL,
    PRIMARY KEY (chunk_id, space)
);

-- One HNSW graph per space, so a scan never mixes two models' vectors. The
-- gateway writes the space id into its query as a literal so the planner can
-- match these predicates (a bind parameter would not).
CREATE INDEX chunk_embeddings_s0_hnsw ON chunk_embeddings USING hnsw (embedding halfvec_cosine_ops) WHERE space = 0;
CREATE INDEX chunk_embeddings_s1_hnsw ON chunk_embeddings USING hnsw (embedding halfvec_cosine_ops) WHERE space = 1;
CREATE INDEX chunk_embeddings_s2_hnsw ON chunk_embeddings USING hnsw (embedding halfvec_cosine_ops) WHERE space = 2;
CREATE INDEX chunk_embeddings_s3_hnsw ON chunk_embeddings USING hnsw (embedding halfvec_cosine_ops) WHERE space = 3;
CREATE INDEX chunk_embeddings_tenant_space_idx ON chunk_embeddings (tenant_id, space);

-- Today's vectors become space 0. O(chunks); fine at current sizes.
INSERT INTO chunk_embeddings (chunk_id, space, tenant_id, embedding)
SELECT id, 0, tenant_id, embedding::halfvec(768) FROM chunks WHERE embedding IS NOT NULL;

ALTER TABLE chunks ALTER COLUMN embedding DROP NOT NULL;

-- The compat path for writers that still fill chunks.embedding (see above).
-- SECURITY DEFINER with a pinned search path: it only copies the inserted
-- row's own vector, so callers need no grant on chunk_embeddings for it.
CREATE FUNCTION chunks_embedding_compat() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
    INSERT INTO chunk_embeddings (chunk_id, space, tenant_id, embedding)
    VALUES (NEW.id, 0, NEW.tenant_id, NEW.embedding::halfvec(768))
    ON CONFLICT (chunk_id, space) DO UPDATE SET embedding = EXCLUDED.embedding;
    RETURN NULL;
END;
$$;
REVOKE EXECUTE ON FUNCTION chunks_embedding_compat() FROM PUBLIC;
CREATE TRIGGER chunks_embedding_compat
    AFTER INSERT OR UPDATE OF embedding ON chunks
    FOR EACH ROW WHEN (NEW.embedding IS NOT NULL)
    EXECUTE FUNCTION chunks_embedding_compat();

ALTER TABLE settings
    ADD COLUMN default_space smallint NOT NULL DEFAULT 0 REFERENCES embedding_spaces (id);
ALTER TABLE tenants
    ADD COLUMN embedding_space      smallint REFERENCES embedding_spaces (id),
    ADD COLUMN embedding_space_next smallint REFERENCES embedding_spaces (id),
    ADD CONSTRAINT tenants_embedding_next_differs CHECK (embedding_space_next IS NULL OR embedding_space_next IS DISTINCT FROM embedding_space);

CREATE TABLE reembed_jobs (
    id           bigserial   PRIMARY KEY,
    tenant_id    text        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    document_id  uuid        NOT NULL REFERENCES documents (id) ON DELETE CASCADE,
    target_space smallint    NOT NULL REFERENCES embedding_spaces (id),
    status       text        NOT NULL DEFAULT 'queued'
                             CHECK (status IN ('queued', 'running', 'done', 'failed')),
    attempts     integer     NOT NULL DEFAULT 0,
    lease_until  timestamptz,
    lease_token  text,
    lease_owner  text,
    -- Provider outages back off without using up attempts, like storage
    -- outages for ingest jobs (00060).
    not_before   timestamptz,
    retries      integer     NOT NULL DEFAULT 0,
    last_error   text,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX reembed_jobs_claimable_idx ON reembed_jobs (status, lease_until, id);
CREATE INDEX reembed_jobs_tenant_idx ON reembed_jobs (tenant_id, target_space, status);
CREATE UNIQUE INDEX reembed_jobs_one_open_idx
    ON reembed_jobs (document_id, target_space) WHERE status IN ('queued', 'running');

CREATE TABLE tenant_embedding_keys (
    tenant_id       text        PRIMARY KEY REFERENCES tenants (id) ON DELETE CASCADE,
    provider        text        NOT NULL CHECK (provider IN ('openai', 'gemini')),
    model           text        NOT NULL CHECK (char_length(model) BETWEEN 1 AND 128),
    -- openai-compatible only; gemini uses the gateway's base URL.
    base_url        text,
    -- Send `dimensions: 768` (OpenAI text-embedding-3-*); off for servers
    -- whose model is 768-wide already and reject the parameter.
    send_dimensions boolean     NOT NULL DEFAULT true,
    key_sealed      bytea       NOT NULL,
    key_last4       text        NOT NULL CHECK (char_length(key_last4) = 4),
    updated_by      text        NOT NULL,
    updated_at      timestamptz NOT NULL DEFAULT now()
);
-- +goose StatementEnd

-- The gateway: reads spaces and vectors, switches a tenant (sets _next and
-- queues the jobs, or cancels: deletes the queued jobs and the half-written
-- space), and keeps the BYOK row.
GRANT SELECT ON embedding_spaces TO conduit_gateway;
GRANT SELECT, DELETE ON chunk_embeddings TO conduit_gateway;
GRANT UPDATE (embedding_space, embedding_space_next) ON tenants TO conduit_gateway;
GRANT SELECT, INSERT, DELETE ON reembed_jobs TO conduit_gateway;
GRANT USAGE ON SEQUENCE reembed_jobs_id_seq TO conduit_gateway;
GRANT SELECT, INSERT, UPDATE, DELETE ON tenant_embedding_keys TO conduit_gateway;

-- The worker: writes vectors (an upsert on re-embed), sets a space's
-- fingerprint once, locks the tenant row while it decides which spaces to
-- write and flips it when a re-embed completes, runs the re-embed queue
-- (the CLI enqueues as the worker too) and reads the BYOK key to embed with.
GRANT SELECT ON embedding_spaces TO conduit_ingest;
GRANT UPDATE (fingerprint) ON embedding_spaces TO conduit_ingest;
GRANT SELECT, INSERT, DELETE ON chunk_embeddings TO conduit_ingest;
GRANT UPDATE (embedding) ON chunk_embeddings TO conduit_ingest;
GRANT SELECT, UPDATE (embedding_space, embedding_space_next) ON tenants TO conduit_ingest;
-- DELETE: the CLI's cancel (ingest.reembed), like the gateway's.
GRANT SELECT, INSERT, DELETE ON reembed_jobs TO conduit_ingest;
GRANT UPDATE (status, attempts, lease_until, lease_token, lease_owner, not_before, retries,
              last_error, updated_at)
    ON reembed_jobs TO conduit_ingest;
GRANT USAGE ON SEQUENCE reembed_jobs_id_seq TO conduit_ingest;
GRANT SELECT ON tenant_embedding_keys TO conduit_ingest;

-- +goose Down
-- +goose StatementBegin
REVOKE ALL ON tenant_embedding_keys, reembed_jobs, chunk_embeddings, embedding_spaces
    FROM conduit_gateway, conduit_ingest;
REVOKE ALL ON SEQUENCE reembed_jobs_id_seq FROM conduit_gateway, conduit_ingest;
REVOKE UPDATE (embedding_space, embedding_space_next) ON tenants FROM conduit_gateway, conduit_ingest;
REVOKE SELECT ON tenants FROM conduit_ingest;

DROP TABLE tenant_embedding_keys;
DROP TABLE reembed_jobs;
ALTER TABLE tenants
    DROP CONSTRAINT tenants_embedding_next_differs,
    DROP COLUMN embedding_space_next,
    DROP COLUMN embedding_space;
ALTER TABLE settings DROP COLUMN default_space;

DROP TRIGGER chunks_embedding_compat ON chunks;
DROP FUNCTION chunks_embedding_compat();
-- Chunks written since Up have their vector in space 0 only; put it back.
-- A chunk that only ever had another space's vector can't be searched by the
-- old schema: its document goes back to the queue to be embedded again.
UPDATE chunks c SET embedding = e.embedding::vector(768)
FROM chunk_embeddings e
WHERE e.chunk_id = c.id AND e.space = 0 AND c.embedding IS NULL;
UPDATE documents SET status = 'pending', updated_at = now()
WHERE id IN (SELECT document_id FROM chunks WHERE embedding IS NULL);
INSERT INTO ingest_jobs (document_id)
SELECT DISTINCT document_id FROM chunks WHERE embedding IS NULL
ON CONFLICT (document_id) WHERE status IN ('queued', 'running') DO NOTHING;
DELETE FROM chunks WHERE embedding IS NULL;
ALTER TABLE chunks ALTER COLUMN embedding SET NOT NULL;

DROP TABLE chunk_embeddings;
DROP TABLE embedding_spaces;
-- +goose StatementEnd
