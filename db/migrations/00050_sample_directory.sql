-- A self-serve workspace (tenant wor_*) starts with no mock directory and no
-- mock accounts, so the sample story could not finish: lookup_user and an
-- approved reset_password both came back NOT_FOUND for finance-admin@acme.example,
-- the account the planted vendor invoice targets. seed_sample_directory gives
-- such a workspace the sample company (Acme) people and accounts. It does
-- nothing for a workspace that already has either, so acme, globex (whose
-- rows carry the isolation canary) and test tenants keep their own data.
-- Nothing here is a real account: a reset only bumps a counter.

-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION seed_sample_directory(tenant text) RETURNS void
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

-- Workspaces that made agents before this migration.
SELECT seed_sample_directory(t.tenant_id)
FROM (SELECT DISTINCT tenant_id FROM agents) t;

-- +goose Down
DROP FUNCTION seed_sample_directory(text);
