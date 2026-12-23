-- Phase 8 review fixes.
--
-- 1. Retrying a switch's failed documents (PUT /v1/settings/embeddings with
--    the space already in progress, embed/settings.go) puts their
--    reembed_jobs rows back in the queue. 00200 gave the gateway no UPDATE on
--    the table, so the retry failed with permission denied as the runtime
--    login. Only the columns a retry resets.
--
-- 2. Admin API keys follow their creator. api_key_creator_role(tenant, user)
--    is that person's role in the workspace now, from Better Auth's member
--    table, so the gateway can cap a key at it (auth.APIKeyVerifier): an admin
--    demoted to member has admin keys that act as a member, and a removed
--    member's keys stop working, whichever way the change was made. It
--    returns 'none' for a person who is no longer a member, and NULL when it
--    doesn't apply: Better Auth's tables are not there yet, the workspace has
--    no organization row (local slugs such as acme), or the creator is not a
--    person (mint-dev-token). SECURITY DEFINER because the gateway has no
--    grant on Better Auth's tables and should not get one: this answers one
--    question about one person.

-- +goose Up
GRANT UPDATE (status, attempts, retries, not_before, last_error, updated_at)
    ON reembed_jobs TO conduit_gateway;

-- +goose StatementBegin
CREATE FUNCTION api_key_creator_role(p_tenant text, p_user text) RETURNS text
LANGUAGE plpgsql STABLE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    known boolean;
    roles text;
BEGIN
    IF to_regclass('public.member') IS NULL OR to_regclass('public.organization') IS NULL
       OR to_regclass('public."user"') IS NULL THEN
        RETURN NULL;
    END IF;
    EXECUTE 'SELECT EXISTS (SELECT 1 FROM public.organization WHERE id = $1)
                AND EXISTS (SELECT 1 FROM public."user" WHERE id = $2)'
        INTO known USING p_tenant, p_user;
    IF NOT known THEN
        RETURN NULL;
    END IF;
    EXECUTE 'SELECT string_agg(role, '','') FROM public.member
             WHERE "organizationId" = $1 AND "userId" = $2'
        INTO roles USING p_tenant, p_user;
    RETURN coalesce(roles, 'none');
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION api_key_creator_role(text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION api_key_creator_role(text, text) TO conduit_gateway;

-- +goose Down
REVOKE UPDATE (status, attempts, retries, not_before, last_error, updated_at)
    ON reembed_jobs FROM conduit_gateway;
DROP FUNCTION api_key_creator_role(text, text);
