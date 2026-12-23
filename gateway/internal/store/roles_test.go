package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/samanx10/conduit/gateway/internal/testdb"
)

// The roles that may hold privileges on Conduit's tables. PUBLIC must hold none.
var grantees = []string{"conduit_gateway", "conduit_ingest", "conduit_web", "conduit_directory_reader", "PUBLIC"}

type relGrants struct {
	// role -> privileges, space separated and sorted; a column grant is
	// written UPDATE(a,b) with the columns sorted. A role with none is absent.
	grants map[string]string
	// Better Auth's tables exist only once `pnpm auth:migrate` has run.
	optional bool
}

const betterAuth = "DELETE INSERT SELECT UPDATE"

// expectedGrants is every relation in schema public and exactly what each
// runtime role may do to it (migration 00100). A migration that adds a table
// or a sequence must grant it and add it here: the test fails on anything in
// public that is missing, and on any grant that differs.
var expectedGrants = map[string]relGrants{
	"agents":               {grants: map[string]string{"conduit_gateway": "INSERT SELECT UPDATE(revoked_at)"}},
	"audit_events":         {grants: map[string]string{"conduit_gateway": "INSERT SELECT"}},
	"audit_events_id_seq":  {grants: map[string]string{"conduit_gateway": "USAGE"}},
	"audit_refusal_counts": {grants: map[string]string{"conduit_gateway": "INSERT SELECT UPDATE(last_at,suppressed_count)"}},
	"chunks": {grants: map[string]string{
		"conduit_gateway": "SELECT",
		"conduit_ingest":  "DELETE INSERT SELECT",
	}},
	"chunks_id_seq":             {grants: map[string]string{"conduit_ingest": "USAGE"}},
	"directory_users":           {grants: map[string]string{"conduit_directory_reader": "SELECT"}},
	"document_deletions":        {grants: map[string]string{"conduit_gateway": "INSERT"}},
	"document_deletions_id_seq": {grants: map[string]string{"conduit_gateway": "USAGE"}},
	"documents": {grants: map[string]string{
		"conduit_gateway": "DELETE INSERT SELECT",
		"conduit_ingest":  "SELECT UPDATE(error,page_count,quality,status,updated_at)",
	}},
	"goose_db_version":        {},
	"goose_db_version_id_seq": {},
	"grants":                  {grants: map[string]string{"conduit_gateway": "DELETE INSERT SELECT UPDATE(tool_name)"}},
	"grants_id_seq":           {grants: map[string]string{"conduit_gateway": "USAGE"}},
	"ingest_jobs": {grants: map[string]string{
		"conduit_gateway": "INSERT SELECT UPDATE(updated_at)",
		"conduit_ingest":  "SELECT UPDATE(attempts,last_error,lease_owner,lease_token,lease_until,not_before,status,storage_retries,updated_at)",
	}},
	"ingest_jobs_id_seq":  {grants: map[string]string{"conduit_gateway": "USAGE"}},
	"ingest_tenant_turns": {grants: map[string]string{"conduit_ingest": "INSERT SELECT UPDATE(last_claimed_at)"}},
	"mock_accounts":       {grants: map[string]string{"conduit_gateway": "SELECT UPDATE(last_reset_at,reset_count)"}},
	"settings": {grants: map[string]string{
		"conduit_gateway": "SELECT",
		"conduit_ingest":  "SELECT",
	}},
	"tenant_model_keys":        {grants: map[string]string{"conduit_gateway": "DELETE INSERT SELECT UPDATE"}},
	"tenants":                  {grants: map[string]string{"conduit_gateway": "INSERT SELECT UPDATE(created_at)"}},
	"storage_deletions":        {grants: map[string]string{"conduit_gateway": "DELETE INSERT SELECT UPDATE(attempts,last_error,not_before)"}},
	"storage_deletions_id_seq": {grants: map[string]string{"conduit_gateway": "USAGE"}},
	"tool_calls": {grants: map[string]string{
		"conduit_gateway": "INSERT SELECT UPDATE(decided_at,decided_by,error,executed_at,reason,requested_audit_id,result,status)",
	}},
	"tool_calls_seq_seq": {grants: map[string]string{"conduit_gateway": "USAGE"}},
	"tools":              {grants: map[string]string{"conduit_gateway": "SELECT UPDATE(created_at)"}},

	"user":         {grants: map[string]string{"conduit_web": betterAuth}, optional: true},
	"session":      {grants: map[string]string{"conduit_web": betterAuth}, optional: true},
	"account":      {grants: map[string]string{"conduit_web": betterAuth}, optional: true},
	"verification": {grants: map[string]string{"conduit_web": betterAuth}, optional: true},
	"jwks":         {grants: map[string]string{"conduit_web": betterAuth}, optional: true},
	"rateLimit":    {grants: map[string]string{"conduit_web": betterAuth}, optional: true},
}

func TestRuntimeGrantsCoverEveryRelation(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	rows, err := pool.Query(ctx, `
		WITH rels AS (
			SELECT c.oid, c.relname::text AS relname, c.relacl
			FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p', 'S', 'v', 'm', 'f')
		), privs AS (
			SELECT r.relname, a.grantee, a.privilege_type AS priv
			FROM rels r, aclexplode(r.relacl) a
			UNION ALL
			SELECT r.relname, a.grantee,
				a.privilege_type || '(' || string_agg(att.attname::text, ',' ORDER BY att.attname) || ')'
			FROM rels r
				JOIN pg_attribute att ON att.attrelid = r.oid AND att.attnum > 0 AND NOT att.attisdropped,
				aclexplode(att.attacl) a
			GROUP BY r.relname, a.grantee, a.privilege_type
		)
		SELECT r.relname, COALESCE(g.name, ''), COALESCE(g.priv, '')
		FROM rels r LEFT JOIN (
			SELECT p.relname, CASE WHEN p.grantee = 0 THEN 'PUBLIC' ELSE ro.rolname::text END AS name, p.priv
			FROM privs p LEFT JOIN pg_roles ro ON ro.oid = p.grantee
		) g ON g.relname = r.relname AND g.name = ANY($1)`, grantees)
	if err != nil {
		t.Fatal(err)
	}
	actual := map[string]map[string][]string{}
	for rows.Next() {
		var rel, role, priv string
		if err := rows.Scan(&rel, &role, &priv); err != nil {
			t.Fatal(err)
		}
		if actual[rel] == nil {
			actual[rel] = map[string][]string{}
		}
		if role != "" {
			actual[rel][role] = append(actual[rel][role], priv)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	for rel, got := range actual {
		want, ok := expectedGrants[rel]
		if !ok {
			t.Errorf("%s has no entry in expectedGrants: grant it to the runtime roles in its migration (see db/migrations/00100_runtime_roles.sql) and list it here", rel)
			continue
		}
		for _, role := range grantees {
			privs := slices.Clone(got[role])
			slices.Sort(privs)
			if g, w := strings.Join(privs, " "), want.grants[role]; g != w {
				t.Errorf("%s, %s: granted %q, want %q", rel, role, g, w)
			}
		}
	}
	for rel, want := range expectedGrants {
		if _, ok := actual[rel]; !ok && !want.optional {
			t.Errorf("%s is listed in expectedGrants but does not exist", rel)
		}
	}
}

// loginPool creates a throwaway LOGIN role that is a member of group, the way
// `migrate logins` makes a service's login, and connects as it.
func loginPool(t *testing.T, owner *pgxpool.Pool, group string) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	var canCreate bool
	if err := owner.QueryRow(ctx, `SELECT rolsuper OR rolcreaterole FROM pg_roles WHERE rolname = current_user`).Scan(&canCreate); err != nil {
		t.Fatal(err)
	}
	if !canCreate {
		t.Skip("DATABASE_URL's role cannot create roles: skipping the runtime login test")
	}
	var exists bool
	if err := owner.QueryRow(ctx, `SELECT to_regrole($1) IS NOT NULL`, group).Scan(&exists); err != nil || !exists {
		t.Fatalf("role %s is missing: migration 00100 has not run (%v)", group, err)
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	login := "conduit_test_" + hex.EncodeToString(b)
	password := hex.EncodeToString(b) + "-pw"
	if _, err := owner.Exec(ctx, `CREATE ROLE `+login+` LOGIN PASSWORD '`+password+`'`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = owner.Exec(context.Background(), `DROP ROLE IF EXISTS `+login) })
	if _, err := owner.Exec(ctx, `GRANT `+group+` TO `+login); err != nil {
		t.Fatal(err)
	}

	cfg, err := pgxpool.ParseConfig(os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.User = login
	cfg.ConnConfig.Password = password
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("connect as %s: %v", login, err)
	}
	return pool
}

func wantDenied(t *testing.T, pool *pgxpool.Pool, what, sql string, args ...any) {
	t.Helper()
	_, err := pool.Exec(context.Background(), sql, args...)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Errorf("%s: want insufficient_privilege (42501), got %v", what, err)
	}
}

func TestGatewayLoginCannotBypassTheGuards(t *testing.T) {
	owner := testdb.Open(t)
	gw := loginPool(t, owner, "conduit_gateway")
	ctx := context.Background()
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	tenant := "roles_test_" + hex.EncodeToString(b)
	agent := "00000000-0000-4000-8000-" + hex.EncodeToString(b) + "0000"

	// What the gateway does every call: write and read the audit log.
	var auditID int64
	if err := gw.QueryRow(ctx, `
		INSERT INTO audit_events (tenant_id, agent_id, tool_name, decision, stage, total_us)
		VALUES ($1, $2, 'search_documents', 'DENIED', 'grant', 1) RETURNING id`, tenant, agent).Scan(&auditID); err != nil {
		t.Fatalf("insert audit row: %v", err)
	}
	var n int
	if err := gw.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE tenant_id = $1`, tenant).Scan(&n); err != nil || n != 1 {
		t.Fatalf("read audit rows: %d, %v", n, err)
	}
	// Hold a call and link it to its audit row, as the risk gate does.
	var callID string
	if err := gw.QueryRow(ctx, `
		INSERT INTO tool_calls (tenant_id, agent_id, tool_name, args, args_hash, expires_at)
		VALUES ($1, $2, 'reset_password', '{}', repeat('a', 64), now() + interval '1 hour') RETURNING id`,
		tenant, agent).Scan(&callID); err != nil {
		t.Fatalf("hold a call: %v", err)
	}
	if _, err := gw.Exec(ctx, `UPDATE tool_calls SET requested_audit_id = $2 WHERE id = $1`, callID, auditID); err != nil {
		t.Fatalf("link the audit row: %v", err)
	}
	if _, err := gw.Exec(ctx, `UPDATE tool_calls SET status = 'rejected', decided_by = 'u', decided_at = now() WHERE id = $1`, callID); err != nil {
		t.Fatalf("decide the call: %v", err)
	}

	// The audit log is append-only by privilege, not only by trigger.
	wantDenied(t, gw, "UPDATE audit_events", `UPDATE audit_events SET reason = 'x' WHERE id = $1`, auditID)
	wantDenied(t, gw, "DELETE audit_events", `DELETE FROM audit_events WHERE id = $1`, auditID)
	wantDenied(t, gw, "TRUNCATE audit_events", `TRUNCATE audit_events`)
	// Held calls are kept, and the call itself is not writable.
	wantDenied(t, gw, "DELETE tool_calls", `DELETE FROM tool_calls WHERE id = $1`, callID)
	wantDenied(t, gw, "TRUNCATE tool_calls", `TRUNCATE tool_calls`)
	wantDenied(t, gw, "UPDATE tool_calls.args", `UPDATE tool_calls SET args = '{"email": "x@y"}' WHERE id = $1`, callID)
	// What an owner or a superuser could do to switch the guards off.
	wantDenied(t, gw, "DISABLE TRIGGER on audit_events", `ALTER TABLE audit_events DISABLE TRIGGER ALL`)
	wantDenied(t, gw, "DISABLE TRIGGER on tool_calls", `ALTER TABLE tool_calls DISABLE TRIGGER tool_calls_guard`)
	wantDenied(t, gw, "session_replication_role", `SET session_replication_role = replica`)
	wantDenied(t, gw, "DROP TABLE", `DROP TABLE audit_events`)
	wantDenied(t, gw, "CREATE TABLE", `CREATE TABLE public.roles_test_scratch (id int)`)

	// The directory: only through lookup_user's role switch, never directly.
	wantDenied(t, gw, "SELECT directory_users directly", `SELECT 1 FROM directory_users`)
	wantDenied(t, gw, "INSERT directory_users", `INSERT INTO directory_users VALUES ($1, 'a@b', 'A', 'B', 'active')`, tenant)
	t.Cleanup(func() {
		_, _ = owner.Exec(context.Background(), `DELETE FROM directory_users WHERE tenant_id = $1`, tenant)
		_, _ = owner.Exec(context.Background(), `DELETE FROM mock_accounts WHERE tenant_id = $1`, tenant)
	})
	if _, err := gw.Exec(ctx, `SELECT seed_sample_directory($1)`, tenant); err != nil {
		t.Fatalf("seed the sample directory: %v", err)
	}
	err := pgx.BeginFunc(ctx, gw, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL ROLE conduit_directory_reader`); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM directory_users WHERE tenant_id = $1`, tenant).Scan(&n)
	})
	if err != nil || n == 0 {
		t.Fatalf("lookup_user's read: %d rows, %v", n, err)
	}

	// The startup check: the owner is flagged, the runtime login is not.
	if why, err := (&Store{pool: gw}).Privileged(ctx); err != nil || why != "" {
		t.Fatalf("runtime login flagged as privileged: %q, %v", why, err)
	}
	if why, err := (&Store{pool: owner}).Privileged(ctx); err != nil || why == "" {
		t.Fatalf("owner not flagged: %q, %v", why, err)
	}
}

func TestIngestLoginReachesOnlyTheQueue(t *testing.T) {
	owner := testdb.Open(t)
	ing := loginPool(t, owner, "conduit_ingest")
	ctx := context.Background()

	var model string
	if err := ing.QueryRow(ctx, `SELECT embedding_model FROM settings`).Scan(&model); err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if _, err := ing.Exec(ctx, `SELECT id FROM ingest_jobs WHERE status = 'queued' ORDER BY id FOR UPDATE SKIP LOCKED LIMIT 1`); err != nil {
		t.Fatalf("claim query: %v", err)
	}
	wantDenied(t, ing, "read agents", `SELECT 1 FROM agents`)
	wantDenied(t, ing, "read audit_events", `SELECT 1 FROM audit_events`)
	wantDenied(t, ing, "write audit_events", `INSERT INTO audit_events (tenant_id, agent_id, tool_name, decision, stage, total_us) VALUES ('t', gen_random_uuid(), 'x', 'DENIED', 'grant', 1)`)
	wantDenied(t, ing, "read tenant_model_keys", `SELECT 1 FROM tenant_model_keys`)
	wantDenied(t, ing, "delete documents", `DELETE FROM documents WHERE false`)
	wantDenied(t, ing, "rewrite a document's acl", `UPDATE documents SET acl = '{}' WHERE false`)
	wantDenied(t, ing, "TRUNCATE chunks", `TRUNCATE chunks`)
}
