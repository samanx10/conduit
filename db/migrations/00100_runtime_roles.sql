-- Separate the schema owner from the services that run (audit finding CD-013).
--
-- The append-only trigger on audit_events and the status machine on tool_calls
-- bind every role except a superuser and the table owner: those can DISABLE
-- TRIGGER, SET session_replication_role = replica, TRUNCATE or DROP. So the
-- migrations run as the owner, and every service connects as a login that is a
-- member of one of these group roles, which own nothing and hold only what that
-- service's SQL needs:
--
--   conduit_gateway  the Go gateway (admin API, /oauth/token, /mcp, approvals)
--   conduit_ingest   the Python worker (claim jobs, write chunks)
--   conduit_web      the Next.js app (Better Auth's tables only)
--
-- Roles are cluster-wide, so they are created only if missing; the grants are
-- per database. The migration sets no passwords: logins (conduit_gateway_login
-- and so on) are made by `migrate logins` or `migrate -logins up` from
-- *_DB_PASSWORD, or by hand in production (docs/DEPLOYMENT.md).
--
-- A NEW TABLE (or sequence) gets no privileges from this file: there are no
-- default privileges on purpose, so nothing is granted by accident. The
-- migration that creates it must also:
--   1. GRANT exactly what each service's SQL does to it, per role, e.g.
--        GRANT SELECT, INSERT ON my_table TO conduit_gateway;
--        GRANT UPDATE (status, updated_at) ON my_table TO conduit_ingest;
--      Use column lists for UPDATE where the code updates a few columns, never
--      DELETE or TRUNCATE on a log, and remember that SELECT ... FOR UPDATE /
--      FOR SHARE needs UPDATE on at least one column, ON CONFLICT DO UPDATE
--      needs UPDATE on the columns it sets, and RETURNING / WHERE need SELECT.
--   2. GRANT USAGE ON SEQUENCE my_table_id_seq TO <role> for each role that
--      inserts into a serial column.
--   3. Revoke it in Down (REVOKE ALL ON my_table FROM ...) before dropping it.
--   4. Add the table and its sequence to expectedGrants in
--      gateway/internal/store/roles_test.go, which fails on any relation in
--      public that is missing there or whose grants differ.

-- +goose Up
-- +goose StatementBegin
DO $$
DECLARE
    r text;
BEGIN
    FOREACH r IN ARRAY ARRAY['conduit_gateway', 'conduit_ingest', 'conduit_web'] LOOP
        IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = r) THEN
            EXECUTE format('CREATE ROLE %I NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS', r);
        END IF;
    END LOOP;
END
$$;
-- +goose StatementEnd

GRANT USAGE ON SCHEMA public TO conduit_gateway, conduit_ingest, conduit_web;

-- The gateway (gateway/internal: store, retrieval, answer, audit, approvals, tools).
GRANT SELECT ON settings TO conduit_gateway;
-- Uploads and BYOK keys create a workspace's row on first use (ON CONFLICT DO NOTHING).
GRANT INSERT ON tenants TO conduit_gateway;
GRANT SELECT, INSERT ON documents TO conduit_gateway;
GRANT SELECT, INSERT ON ingest_jobs TO conduit_gateway;
GRANT USAGE ON SEQUENCE ingest_jobs_id_seq TO conduit_gateway;
GRANT SELECT ON chunks TO conduit_gateway;
GRANT SELECT, INSERT, UPDATE, DELETE ON tenant_model_keys TO conduit_gateway;
-- Agents are revoked, never deleted. UPDATE (revoked_at) also covers the
-- approval check's FOR SHARE lock.
GRANT SELECT, INSERT ON agents TO conduit_gateway;
GRANT UPDATE (revoked_at) ON agents TO conduit_gateway;
-- The registry is written by migrations. UPDATE (created_at) exists only so the
-- approval check can take its FOR SHARE row lock; no decision reads it.
GRANT SELECT ON tools TO conduit_gateway;
GRANT UPDATE (created_at) ON tools TO conduit_gateway;
-- CreateGrant is an upsert that sets tool_name to itself.
GRANT SELECT, INSERT, DELETE ON grants TO conduit_gateway;
GRANT UPDATE (tool_name) ON grants TO conduit_gateway;
GRANT USAGE ON SEQUENCE grants_id_seq TO conduit_gateway;
-- Append-only by privilege now, as well as by trigger.
GRANT SELECT, INSERT ON audit_events TO conduit_gateway;
GRANT USAGE ON SEQUENCE audit_events_id_seq TO conduit_gateway;
-- Only the columns written after the insert; the triggers still check every
-- transition. No DELETE, no TRUNCATE.
GRANT SELECT, INSERT ON tool_calls TO conduit_gateway;
GRANT UPDATE (requested_audit_id, status, decided_by, decided_at, reason, executed_at, result, error)
    ON tool_calls TO conduit_gateway;
GRANT USAGE ON SEQUENCE tool_calls_seq_seq TO conduit_gateway;
-- reset_password bumps the counter.
GRANT SELECT ON mock_accounts TO conduit_gateway;
GRANT UPDATE (reset_count, last_reset_at) ON mock_accounts TO conduit_gateway;
-- lookup_user reads the directory only after SET LOCAL ROLE
-- conduit_directory_reader. INHERIT FALSE: the gateway's own rights do not
-- include the directory, so the SQL template is the only way in.
GRANT conduit_directory_reader TO conduit_gateway WITH INHERIT FALSE, SET TRUE;

-- A new workspace's sample directory is written by its owner, so the gateway
-- needs no write access to directory_users. The body is fixed and the search
-- path pinned, which is what makes SECURITY DEFINER safe here.
ALTER FUNCTION seed_sample_directory(text) SECURITY DEFINER SET search_path = public, pg_temp;
REVOKE EXECUTE ON FUNCTION seed_sample_directory(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION seed_sample_directory(text) TO conduit_gateway;

-- The ingest worker (ingest/ingest/worker.py, db.py).
GRANT SELECT ON settings TO conduit_ingest;
GRANT SELECT ON documents TO conduit_ingest;
GRANT UPDATE (status, page_count, quality, error, updated_at) ON documents TO conduit_ingest;
-- The claim's FOR UPDATE SKIP LOCKED is covered by these columns.
GRANT SELECT ON ingest_jobs TO conduit_ingest;
GRANT UPDATE (status, attempts, lease_until, last_error, updated_at, lease_token, lease_owner,
              not_before, storage_retries)
    ON ingest_jobs TO conduit_ingest;
-- A re-ingest replaces a document's chunks.
GRANT SELECT, INSERT, DELETE ON chunks TO conduit_ingest;
GRANT USAGE ON SEQUENCE chunks_id_seq TO conduit_ingest;

-- Tables from 00080 and 00090, which run before this migration.
-- Refusal summaries (00080): the gateway upserts one row per window; the
-- guard trigger lets only the count and last_at change.
GRANT SELECT, INSERT ON audit_refusal_counts TO conduit_gateway;
GRANT UPDATE (suppressed_count, last_at) ON audit_refusal_counts TO conduit_gateway;
-- Document delete and quotas (00090). The quota check locks the tenant row
-- (SELECT ... FOR UPDATE needs UPDATE on a column) and a delete locks the
-- document's jobs before deleting it; chunks and jobs go by ON DELETE CASCADE,
-- which runs as the owner.
GRANT SELECT, UPDATE (created_at) ON tenants TO conduit_gateway;
GRANT DELETE ON documents TO conduit_gateway;
GRANT UPDATE (updated_at) ON ingest_jobs TO conduit_gateway;
-- The deletion trace is append-only: insert, never change.
GRANT INSERT ON document_deletions TO conduit_gateway;
GRANT USAGE ON SEQUENCE document_deletions_id_seq TO conduit_gateway;
-- The stored-object outbox: written with the delete, retried, then removed.
GRANT SELECT, INSERT, DELETE ON storage_deletions TO conduit_gateway;
GRANT UPDATE (attempts, last_error, not_before) ON storage_deletions TO conduit_gateway;
GRANT USAGE ON SEQUENCE storage_deletions_id_seq TO conduit_gateway;
-- The fair claim reads and upserts each tenant's last turn.
GRANT SELECT, INSERT ON ingest_tenant_turns TO conduit_ingest;
GRANT UPDATE (last_claimed_at) ON ingest_tenant_turns TO conduit_ingest;

-- The web app reaches only Better Auth's tables. They are created by
-- `pnpm auth:migrate` (Better Auth's CLI, as the owner), not by goose, so they
-- may not exist yet: this function grants whichever do, and `migrate logins`
-- calls it again after every run, so the order of the two migrations does not
-- matter. A Better Auth plugin that adds a table needs its name added here.
-- +goose StatementBegin
CREATE FUNCTION grant_auth_tables() RETURNS void
LANGUAGE plpgsql AS $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['user', 'session', 'account', 'verification', 'jwks', 'rateLimit'] LOOP
        IF to_regclass(format('public.%I', t)) IS NOT NULL THEN
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON public.%I TO conduit_web', t);
        END IF;
    END LOOP;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION grant_auth_tables() FROM PUBLIC;
SELECT grant_auth_tables();

-- +goose Down
-- +goose StatementBegin
DO $$
DECLARE
    r text;
BEGIN
    FOREACH r IN ARRAY ARRAY['conduit_gateway', 'conduit_ingest', 'conduit_web'] LOOP
        CONTINUE WHEN NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = r);
        EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA public FROM %I', r);
        EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM %I', r);
        EXECUTE format('REVOKE ALL ON ALL FUNCTIONS IN SCHEMA public FROM %I', r);
        EXECUTE format('REVOKE ALL ON SCHEMA public FROM %I', r);
        -- Roles are cluster-wide: drop one only when no database still grants
        -- it anything (pg_shdepend is shared across databases). Its logins
        -- lose the membership; `migrate logins` grants it again after Up.
        IF NOT EXISTS (SELECT 1 FROM pg_shdepend d JOIN pg_roles o ON o.oid = d.refobjid
                       WHERE o.rolname = r AND d.refclassid = 'pg_authid'::regclass) THEN
            EXECUTE format('DROP ROLE %I', r);
        END IF;
    END LOOP;
END
$$;
-- +goose StatementEnd
DROP FUNCTION grant_auth_tables();
ALTER FUNCTION seed_sample_directory(text) SECURITY INVOKER RESET search_path;
GRANT EXECUTE ON FUNCTION seed_sample_directory(text) TO PUBLIC;
