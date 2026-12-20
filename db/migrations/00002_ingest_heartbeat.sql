-- Ingest lease fencing.
--
-- Every claim writes a fresh lease_token. The worker renews its lease
-- (heartbeat) and checks the token inside every transaction that writes, so a
-- worker that lost its lease can't commit over the worker that took the job
-- over. lease_owner is for operators only (host:pid of the claimer).

-- +goose Up
ALTER TABLE ingest_jobs
    ADD COLUMN lease_token text,
    ADD COLUMN lease_owner text;

-- +goose Down
ALTER TABLE ingest_jobs
    DROP COLUMN lease_owner,
    DROP COLUMN lease_token;
