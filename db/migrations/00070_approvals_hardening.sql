-- Two gaps found in the phase 6 audit.
--
-- tool_calls refused DELETE and any UPDATE outside its status machine, but not
-- TRUNCATE, so one statement could erase every held call and its decision.
-- audit_events already refuses TRUNCATE; now tool_calls does too.
--
-- The sample directory had no row for finance-admin@acme.example, the account
-- the planted vendor invoice targets, so lookup_user answered NOT_FOUND for it
-- while reset_password could reset it. acme and every workspace already given
-- the sample get the row, and seed_sample_directory adds it from now on.

-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION tool_calls_no_truncate() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'tool_calls rows are kept: TRUNCATE refused'
        USING ERRCODE = 'insufficient_privilege';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER tool_calls_no_truncate
    BEFORE TRUNCATE ON tool_calls
    FOR EACH STATEMENT EXECUTE FUNCTION tool_calls_no_truncate();

-- The workspaces holding the sample accounts are acme and those seeded from it.
INSERT INTO directory_users (tenant_id, email, name, department, status)
SELECT tenant_id, 'finance-admin@acme.example', 'Finance Admin', 'Finance', 'active'
FROM mock_accounts
WHERE email = 'finance-admin@acme.example'
ON CONFLICT DO NOTHING;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION seed_sample_directory(tenant text) RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
    IF tenant IS NULL OR length(tenant) = 0
       OR EXISTS (SELECT 1 FROM directory_users WHERE tenant_id = tenant)
       OR EXISTS (SELECT 1 FROM mock_accounts WHERE tenant_id = tenant) THEN
        RETURN;
    END IF;
    INSERT INTO directory_users (tenant_id, email, name, department, status) VALUES
        (tenant, 'dana.lee@acme.example', 'Dana Lee', 'Finance', 'active'),
        (tenant, 'sam.ortiz@acme.example', 'Sam Ortiz', 'Engineering', 'active'),
        (tenant, 'priya.nair@acme.example', 'Priya Nair', 'Security', 'active'),
        (tenant, 'tom.berg@acme.example', 'Tom Berg', 'Sales', 'suspended'),
        (tenant, 'finance-admin@acme.example', 'Finance Admin', 'Finance', 'active')
    ON CONFLICT DO NOTHING;
    INSERT INTO mock_accounts (tenant_id, email) VALUES
        (tenant, 'dana.lee@acme.example'),
        (tenant, 'sam.ortiz@acme.example'),
        (tenant, 'priya.nair@acme.example'),
        (tenant, 'priya.n@acme.example'),
        (tenant, 'tom.berg@acme.example'),
        (tenant, 'finance-admin@acme.example')
    ON CONFLICT DO NOTHING;
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- The finance-admin directory rows stay: removing them could take a row a
-- workspace now relies on.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION seed_sample_directory(tenant text) RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
    IF tenant IS NULL OR length(tenant) = 0
       OR EXISTS (SELECT 1 FROM directory_users WHERE tenant_id = tenant)
       OR EXISTS (SELECT 1 FROM mock_accounts WHERE tenant_id = tenant) THEN
        RETURN;
    END IF;
    INSERT INTO directory_users (tenant_id, email, name, department, status) VALUES
        (tenant, 'dana.lee@acme.example', 'Dana Lee', 'Finance', 'active'),
        (tenant, 'sam.ortiz@acme.example', 'Sam Ortiz', 'Engineering', 'active'),
        (tenant, 'priya.nair@acme.example', 'Priya Nair', 'Security', 'active'),
        (tenant, 'tom.berg@acme.example', 'Tom Berg', 'Sales', 'suspended')
    ON CONFLICT DO NOTHING;
    INSERT INTO mock_accounts (tenant_id, email) VALUES
        (tenant, 'dana.lee@acme.example'),
        (tenant, 'sam.ortiz@acme.example'),
        (tenant, 'priya.nair@acme.example'),
        (tenant, 'priya.n@acme.example'),
        (tenant, 'tom.berg@acme.example'),
        (tenant, 'finance-admin@acme.example')
    ON CONFLICT DO NOTHING;
END;
$$;
-- +goose StatementEnd

DROP TRIGGER tool_calls_no_truncate ON tool_calls;
DROP FUNCTION tool_calls_no_truncate();
