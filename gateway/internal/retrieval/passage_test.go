package retrieval_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgvector/pgvector-go"

	"github.com/samanx10/conduit/gateway/internal/embed"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
)

func TestParseChunkID(t *testing.T) {
	for in, want := range map[string]int64{"c_1": 1, "c_42": 42} {
		if got, err := retrieval.ParseChunkID(in); err != nil || got != want {
			t.Fatalf("%s: %d %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "1", "c_", "c_-1", "c_0", "c_1x", "d_1", "c_99999999999999999999"} {
		if _, err := retrieval.ParseChunkID(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

// get_passage takes an id straight from an agent, so it is the obvious place to
// try a guessed id from another tenant. The answer must be indistinguishable
// from a chunk that does not exist.
func TestPassageIsTenantScoped(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	embedder := embed.NewHashing(768)
	repo := retrieval.NewRepository(pool, embedder)

	b := make([]byte, 4)
	_, _ = rand.Read(b)
	suffix := hex.EncodeToString(b)
	seed := func(tenant string, acl []string, status string) string {
		if _, err := pool.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, $1) ON CONFLICT DO NOTHING`, tenant); err != nil {
			t.Fatal(err)
		}
		var doc string
		if err := pool.QueryRow(ctx, `INSERT INTO documents (tenant_id, title, source_uri, mime, status, acl)
			VALUES ($1, 'Doc', $2, 'text/plain', $3, $4) RETURNING id`,
			tenant, "test://"+tenant+"/"+status+"/"+hex.EncodeToString(b)+acl2s(acl), status, acl).Scan(&doc); err != nil {
			t.Fatal(err)
		}
		vec, _ := embedder.Embed(ctx, []string{"text"})
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO chunks (tenant_id, document_id, ord, text, acl, embedding)
			VALUES ($1, $2, 0, 'text', $3, $4) RETURNING id`, tenant, doc, acl, pgvector.NewVector(vec[0])).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return retrieval.ChunkID(id)
	}
	a, other := "pa_"+suffix, "pb_"+suffix
	open := seed(a, []string{}, "ready")
	hr := seed(a, []string{"hr"}, "ready")
	pending := seed(a, []string{}, "pending")
	foreign := seed(other, []string{}, "ready")

	cases := []struct {
		name  string
		scope retrieval.Scope
		id    string
		ok    bool
	}{
		{"own chunk", retrieval.Scope{Tenant: a}, open, true},
		{"other tenant's chunk", retrieval.Scope{Tenant: a}, foreign, false},
		{"ACL chunk without the group", retrieval.Scope{Tenant: a}, hr, false},
		{"ACL chunk with the group", retrieval.Scope{Tenant: a, Groups: []string{"hr"}}, hr, true},
		{"document not ready", retrieval.Scope{Tenant: a}, pending, false},
		{"no such chunk", retrieval.Scope{Tenant: a}, "c_999999999999", false},
		{"malformed id", retrieval.Scope{Tenant: a}, "1 OR 1=1", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hit, err := repo.Passage(ctx, tc.scope, tc.id)
			if tc.ok && (err != nil || hit.ChunkID != tc.id) {
				t.Fatalf("got %+v %v", hit, err)
			}
			if !tc.ok && !errors.Is(err, retrieval.ErrNotFound) {
				t.Fatalf("want not found, got %+v %v", hit, err)
			}
		})
	}
	if _, err := repo.Passage(ctx, retrieval.Scope{}, open); !errors.Is(err, retrieval.ErrNoTenant) {
		t.Fatalf("no tenant: %v", err)
	}
}

func acl2s(acl []string) string {
	out := ""
	for _, g := range acl {
		out += "/" + g
	}
	return out
}
