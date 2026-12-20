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
