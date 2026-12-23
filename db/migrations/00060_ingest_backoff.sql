-- Ingest backoff for storage outages.
--
-- When object storage is down or its credentials are missing, the worker puts
-- the job back with not_before set, doubling the wait each time (storage_retries
-- counts them). Those waits don't use up the job's attempts, so an outage can't
-- fail the whole backlog. The claim skips queued jobs until not_before passes.

-- +goose Up
ALTER TABLE ingest_jobs
    ADD COLUMN not_before timestamptz,
    ADD COLUMN storage_retries integer NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE ingest_jobs
    DROP COLUMN storage_retries,
    DROP COLUMN not_before;
