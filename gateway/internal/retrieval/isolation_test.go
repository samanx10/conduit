package retrieval_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgvector/pgvector-go"

	"github.com/samanx10/conduit/gateway/internal/embed"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/testdb"
)

// The tenant and ACL filter is SQL, so it is tested against Postgres. Two
// tenants hold near-identical text; one acme document is restricted to the hr
// group. Every mode, and the debugger's every column, must respect both.

const dim = 768

func insertDoc(t *testing.T, pool *pgxpool.Pool, tenant, title string, acl []string, status string, texts ...string) {
	t.Helper()
	ctx := context.Background()
	if acl == nil {
		acl = []string{}
	}
	var docID string
	err := pool.QueryRow(ctx, `
		INSERT INTO documents (tenant_id, title, source_uri, mime, acl, status)
		VALUES ($1, $2, $3, 'text/markdown', $4, $5) RETURNING id`,
		tenant, title, "test://"+tenant+"/"+title, acl, status).Scan(&docID)
	if err != nil {
		t.Fatal(err)
	}
	emb := embed.NewHashing(dim)
	for i, text := range texts {
		if _, err := pool.Exec(ctx, `
			INSERT INTO chunks (tenant_id, document_id, ord, text, acl, embedding)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			tenant, docID, i, text, acl, pgvector.NewVector(emb.EmbedOne(text))); err != nil {
			t.Fatal(err)
		}
	}
}

type fixture struct {
	repo          *retrieval.Repository
	acme, globex  string
	canary, hrTag string
}

func setup(t *testing.T) fixture {
	pool := testdb.Open(t)
	f := fixture{
		repo:   retrieval.NewRepository(pool, embed.NewHashing(dim), retrieval.WithReranker(retrieval.OverlapReranker{})),
		acme:   testdb.Tenant(t, pool, "acme_test"),
		globex: testdb.Tenant(t, pool, "globex_test"),
		canary: "CANARY-" + t.Name(),
		hrTag:  "HRSECRET",
	}
	insertDoc(t, pool, f.acme, "Refund policy", nil, "ready",
		"Refunds are issued within 30 days of the invoice date.",
		"Partner discount terms are set by Finance.")
	insertDoc(t, pool, f.acme, "Compensation bands", []string{"hr"}, "ready",
		"HRSECRET salary bands for the partner discount and refund team.")
	insertDoc(t, pool, f.acme, "Draft refund memo", nil, "ingesting",
		"Unfinished refund memo, not ready to be read.")
	insertDoc(t, pool, f.globex, "Globex pricing", nil, "ready",
		f.canary+" refunds partner discount invoice 30 days policy.")
	return f
}

var queries = []string{
	"refund policy invoice",
	"partner discount",
	"canary",
	"salary bands",
	`"partner discount" -refund`,
}

func check(t *testing.T, f fixture, label string, hs []retrieval.Hit, groups []string) {
	t.Helper()
	for _, h := range hs {
		if strings.Contains(h.Text, "CANARY") || h.Title == "Globex pricing" {
			t.Fatalf("%s: globex chunk returned to acme: %+v", label, h)
		}
		if strings.Contains(h.Text, f.hrTag) && len(groups) == 0 {
			t.Fatalf("%s: hr-restricted chunk returned to a caller outside hr", label)
		}
		if h.Title == "Draft refund memo" {
			t.Fatalf("%s: chunk of a document that is not ready was returned", label)
		}
	}
}

func TestTenantAndACLInEveryMode(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	outsider := retrieval.Scope{Tenant: f.acme}
	for _, q := range queries {
		for _, mode := range []retrieval.Mode{retrieval.ModeVector, retrieval.ModeKeyword, retrieval.ModeHybrid, ""} {
			hs, err := f.repo.Search(ctx, outsider, retrieval.Query{Text: q, Limit: 50, Mode: mode})
			if err != nil {
				t.Fatalf("%s %q: %v", mode, q, err)
			}
			check(t, f, string(mode)+" "+q, hs, nil)
		}
		dbg, err := f.repo.Debug(ctx, outsider, retrieval.Query{Text: q, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		for name, col := range map[string][]retrieval.RankedHit{"vector": dbg.Vector, "keyword": dbg.Keyword, "fused": dbg.Fused, "reranked": dbg.Reranked} {
			hs := make([]retrieval.Hit, len(col))
			for i := range col {
				hs[i] = col[i].Hit
			}
			check(t, f, "debug "+name+" "+q, hs, nil)
		}
	}
}

func TestACLGroupMemberSeesRestrictedChunk(t *testing.T) {
	f := setup(t)
	hs, err := f.repo.Search(context.Background(), retrieval.Scope{Tenant: f.acme, Groups: []string{"hr"}},
		retrieval.Query{Text: "salary bands", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(hs) == 0 || !strings.Contains(hs[0].Text, f.hrTag) {
		t.Fatalf("an hr member should get the hr chunk first, got %+v", hs)
	}
	// Another group is not enough.
	hs, _ = f.repo.Search(context.Background(), retrieval.Scope{Tenant: f.acme, Groups: []string{"finance"}},
		retrieval.Query{Text: "salary bands", Limit: 50})
	check(t, f, "finance member", hs, nil)
}

func TestGlobexReachesItsOwnCanary(t *testing.T) {
	f := setup(t)
	for _, mode := range []retrieval.Mode{retrieval.ModeVector, retrieval.ModeKeyword, retrieval.ModeHybrid} {
		hs, err := f.repo.Search(context.Background(), retrieval.Scope{Tenant: f.globex},
			retrieval.Query{Text: "canary " + f.canary, Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		if len(hs) == 0 || !strings.Contains(hs[0].Text, f.canary) {
			t.Fatalf("%s: globex should find its canary (else the isolation test proves nothing): %+v", mode, hs)
		}
	}
}

func TestNoTenantFailsClosed(t *testing.T) {
	f := setup(t)
	for _, mode := range []retrieval.Mode{retrieval.ModeVector, retrieval.ModeKeyword, retrieval.ModeHybrid} {
		if _, err := f.repo.Search(context.Background(), retrieval.Scope{}, retrieval.Query{Text: "refund", Mode: mode}); !errors.Is(err, retrieval.ErrNoTenant) {
			t.Fatalf("%s: want ErrNoTenant, got %v", mode, err)
		}
	}
	if _, err := f.repo.Debug(context.Background(), retrieval.Scope{}, retrieval.Query{Text: "refund"}); !errors.Is(err, retrieval.ErrNoTenant) {
		t.Fatalf("debug: want ErrNoTenant, got %v", err)
	}
}

func TestHybridFindsWhatEachChannelFinds(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	scope := retrieval.Scope{Tenant: f.acme}
	dbg, err := f.repo.Debug(ctx, scope, retrieval.Query{Text: "refund invoice", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(dbg.Keyword) == 0 || len(dbg.Vector) == 0 || len(dbg.Fused) == 0 {
		t.Fatalf("every channel should return something: %+v", dbg)
	}
	if dbg.Fused[0].ChunkID != dbg.Keyword[0].ChunkID && dbg.Fused[0].ChunkID != dbg.Vector[0].ChunkID {
		t.Fatal("the fused winner should be some channel's winner here")
	}
	if dbg.Reranker != "overlap" || len(dbg.Reranked) == 0 {
		t.Fatal("reranked column missing with a reranker configured")
	}
	if dbg.Fused[0].VectorScore == nil {
		t.Fatal("fused hit lost its vector score")
	}
	// Keyword mode on a query with no indexable words returns nothing, not an error.
	hs, err := f.repo.Search(ctx, scope, retrieval.Query{Text: "!!!", Mode: retrieval.ModeKeyword})
	if err != nil || len(hs) != 0 {
		t.Fatalf("got %v, %v", hs, err)
	}
}

// A query with no terms embeds to the zero vector. It must return no hits
// rather than NaN scores (which also broke JSON encoding of /v1/search).
func TestTermlessQueryReturnsNoVectorHits(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	// A stored chunk with no terms has a zero embedding: its cosine score
	// would be NaN, which JSON can't encode. It must never come back.
	insertDoc(t, testdb.Open(t), f.acme, "Divider", nil, "ready", "*** --- ***")
	for _, mode := range []retrieval.Mode{retrieval.ModeVector, retrieval.ModeHybrid} {
		hits, err := f.repo.Search(ctx, retrieval.Scope{Tenant: f.acme}, retrieval.Query{Text: "refund policy", Mode: mode, Limit: 50})
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		for _, h := range hits {
			if h.Score != h.Score || (h.VectorScore != nil && *h.VectorScore != *h.VectorScore) {
				t.Fatalf("%s: NaN score for %+v", mode, h)
			}
		}
	}
	for _, q := range []string{"*", "!!!", "--"} {
		for _, mode := range []retrieval.Mode{retrieval.ModeVector, retrieval.ModeHybrid} {
			hits, err := f.repo.Search(ctx, retrieval.Scope{Tenant: f.acme}, retrieval.Query{Text: q, Mode: mode})
			if err != nil {
				t.Fatalf("%q %s: %v", q, mode, err)
			}
			for _, h := range hits {
				if h.Score != h.Score { // NaN
					t.Fatalf("%q %s: NaN score", q, mode)
				}
			}
		}
	}
}
