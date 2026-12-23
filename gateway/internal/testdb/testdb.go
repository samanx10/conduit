// Package testdb gives integration tests a migrated Postgres, or skips them.
//
// Tests that prove tenant and ACL isolation must run against real SQL, not a
// mock: the filter is SQL. They use DATABASE_URL (CI runs the migrations
// before `go test`), and each test creates uniquely named tenants and deletes
// them afterwards, so they can share a database with dev data.
package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Login creates a throwaway LOGIN role that is a member of group (for example
// conduit_gateway), the way `migrate -logins` makes a service's login, and
// connects as it, so a test runs with exactly the runtime grants. It skips
// when DATABASE_URL's role can't create roles.
func Login(t *testing.T, owner *pgxpool.Pool, group string) *pgxpool.Pool {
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

func Open(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL not set: skipping Postgres integration test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Skipf("database unavailable: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Skipf("database unavailable: %v", err)
	}
	var ok bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('tenant_model_keys') IS NOT NULL`).Scan(&ok); err != nil || !ok {
		pool.Close()
		t.Skip("schema not migrated: run `go run ./cmd/migrate up` first")
	}
	t.Cleanup(pool.Close)
	return pool
}

// Tenant creates a tenant with a random id and removes it (and, by cascade,
// its documents, chunks and keys) when the test ends.
func Tenant(t *testing.T, pool *pgxpool.Pool, prefix string) string {
	t.Helper()
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	id := prefix + "_" + hex.EncodeToString(b)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, $1)`, id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM tenants WHERE id = $1`, id)
	})
	return id
}
