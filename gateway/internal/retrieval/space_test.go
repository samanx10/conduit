package retrieval

import (
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgvector/pgvector-go"

	"github.com/samanx10/conduit/gateway/internal/embed"
	"github.com/samanx10/conduit/gateway/internal/testdb"
)

// Embedding spaces against real Postgres: a fixed-vector fake space 9 (the
// join and the per-space filter without a model), the degrade path, and the
// HNSW starvation that iterative scan fixes (ADR-008, CBE-04).

// fixedEmbedder maps known texts to fixed vectors; anything else is an error,
// so a test notices a text it did not plan for.
type fixedEmbedder struct {
	vecs map[string][]float32
	err  error
}

func (f fixedEmbedder) Model() string { return "fixed" }
func (f fixedEmbedder) Dim() int      { return embed.Width }
func (f fixedEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v, ok := f.vecs[t]
		if !ok {
			return nil, errors.New("fixedEmbedder: unknown text " + t)
		}
		out[i] = v
	}
	return out, nil
}

// axis is a unit vector along dimension i, plus a little deterministic noise.
func axis(i int, seed uint64) []float32 {
	r := rand.New(rand.NewPCG(seed, 7))
	v := make([]float32, embed.Width)
	for j := range v {
		v[j] = float32(r.Float64()*0.02 - 0.01)
	}
	v[i] = 1
	return v
}

func neg(v []float32) []float32 {
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = -x
	}
	return out
}

// addDoc inserts a ready document with chunks (no chunks.embedding, so the
// compat trigger stays out of it) and their vectors in one space.
func addDoc(t *testing.T, pool *pgxpool.Pool, tenant, title string, space int16, texts []string, vecs [][]float32) []int64 {
	t.Helper()
	ctx := context.Background()
	var docID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO documents (tenant_id, title, source_uri, mime, status)
		VALUES ($1, $2, $3, 'text/markdown', 'ready') RETURNING id`,
		tenant, title, "test://"+tenant+"/"+title).Scan(&docID); err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, len(texts))
	for i, text := range texts {
		if err := pool.QueryRow(ctx, `
			INSERT INTO chunks (tenant_id, document_id, ord, text) VALUES ($1, $2, $3, $4) RETURNING id`,
			tenant, docID, i, text).Scan(&ids[i]); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO chunk_embeddings (chunk_id, space, tenant_id, embedding) VALUES ($1, $2, $3, $4)`,
			ids[i], space, tenant, pgvector.NewHalfVector(vecs[i])); err != nil {
			t.Fatal(err)
		}
	}
	return ids
}

// fakeSpace adds embedding space 9 for the length of the test. It has no
// HNSW index (00200 creates them for 0-3), so the query is exact.
func fakeSpace(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		INSERT INTO embedding_spaces (id, name, provider, model, dim, query_prefix, min_evidence_score, min_coverage)
		VALUES (9, 'test-fixed-9', 'local', 'fixed', 768, 'q: ', 0.42, 0.7)
		ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	// Registered first, so it runs after the tenants' cleanups (LIFO) have
	// removed every vector that references the space.
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM embedding_spaces WHERE id = 9`)
	})
}

func onSpace(t *testing.T, pool *pgxpool.Pool, tenant string, space int16) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `UPDATE tenants SET embedding_space = $2 WHERE id = $1`, tenant, space); err != nil {
		t.Fatal(err)
	}
}

func TestSpaceNineSearchesOnlyItsOwnVectors(t *testing.T) {
	pool := testdb.Open(t)
	fakeSpace(t, pool)
	acme := testdb.Tenant(t, pool, "space9_acme")
	other := testdb.Tenant(t, pool, "space9_other")
	onSpace(t, pool, acme, 9)
	onSpace(t, pool, other, 9)

	query := axis(3, 1)
	// acme: one chunk near the query, one far, both in space 9; and a third
	// whose only vector is in space 0, exactly on the query: if spaces mixed,
	// it would win.
	near := addDoc(t, pool, acme, "Near", 9, []string{"refunds within 30 days"}, [][]float32{axis(3, 2)})
	addDoc(t, pool, acme, "Far", 9, []string{"vpn client version"}, [][]float32{axis(5, 3)})
	addDoc(t, pool, acme, "Other space", 0, []string{"space zero row"}, [][]float32{query})
	// Another tenant in the same space with an even closer chunk.
	addDoc(t, pool, other, "Foreign", 9, []string{"FOREIGN refunds"}, [][]float32{query})

	res := embed.NewDBResolver(pool)
	res.Local = fixedEmbedder{vecs: map[string][]float32{"q: refund window": query}}
	repo := NewRepository(pool, embed.NewHashing(embed.Width), WithSpaces(res))

	got, err := repo.SearchInfo(context.Background(), Scope{Tenant: acme}, Query{Text: "refund   window", Mode: ModeVector, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if got.Degraded || got.Space != "test-fixed-9" || got.MinScore != 0.42 || got.MinCoverage != 0.7 {
		t.Fatalf("space info = %+v", got)
	}
	if len(got.Hits) != 2 || got.Hits[0].ChunkID != ChunkID(near[0]) {
		t.Fatalf("hits = %+v, want Near first and two hits (space 9 of acme only)", got.Hits)
	}
	for _, h := range got.Hits {
		if strings.Contains(h.Text, "FOREIGN") || h.Title == "Other space" {
			t.Fatalf("hit from another tenant or another space: %+v", h)
		}
		if h.VectorScore == nil || *h.VectorScore != h.Score {
			t.Fatalf("vector score not set: %+v", h)
		}
	}
	if got.Hits[0].Score < got.Hits[1].Score {
		t.Fatal("hits not sorted by similarity")
	}
}

func TestEmbedderDownDegradesToKeyword(t *testing.T) {
	pool := testdb.Open(t)
	fakeSpace(t, pool)
	acme := testdb.Tenant(t, pool, "degrade")
	onSpace(t, pool, acme, 9)
	addDoc(t, pool, acme, "Refund policy", 9, []string{"Refunds are issued within 30 days of the invoice date."}, [][]float32{axis(1, 1)})

	res := embed.NewDBResolver(pool)
	res.Local = fixedEmbedder{err: errors.New("connection refused")}
	degradedCalls := 0
	repo := NewRepository(pool, embed.NewHashing(embed.Width), WithSpaces(res), WithDegradedHook(func() { degradedCalls++ }))
	ctx := context.Background()
	scope := Scope{Tenant: acme}

	hybrid, err := repo.SearchInfo(ctx, scope, Query{Text: "refund invoice", Limit: 5})
	if err != nil {
		t.Fatalf("hybrid must not fail when the embedder is down: %v", err)
	}
	if !hybrid.Degraded || len(hybrid.Hits) != 1 || hybrid.Hits[0].VectorScore != nil {
		t.Fatalf("hybrid = %+v, want one keyword-only hit, degraded", hybrid)
	}
	vec, err := repo.SearchInfo(ctx, scope, Query{Text: "refund invoice", Mode: ModeVector})
	if err != nil || !vec.Degraded || len(vec.Hits) != 0 {
		t.Fatalf("vector = %+v, %v; want no hits, degraded, no error", vec, err)
	}
	kw, err := repo.SearchInfo(ctx, scope, Query{Text: "refund invoice", Mode: ModeKeyword})
	if err != nil || kw.Degraded || len(kw.Hits) != 1 {
		t.Fatalf("keyword = %+v, %v; keyword mode never needs the embedder", kw, err)
	}
	dbg, err := repo.Debug(ctx, scope, Query{Text: "refund invoice"})
	if err != nil || !dbg.Degraded || len(dbg.Vector) != 0 || len(dbg.Fused) != 1 || dbg.Space != "test-fixed-9" {
		t.Fatalf("debug = %+v, %v", dbg, err)
	}
	if degradedCalls != 3 {
		t.Fatalf("degraded hook called %d times, want 3 (hybrid, vector, debug)", degradedCalls)
	}
}

func TestDefaultSpaceIsHashingAndMatchesLegacyWriters(t *testing.T) {
	pool := testdb.Open(t)
	acme := testdb.Tenant(t, pool, "legacy")
	ctx := context.Background()
	h := embed.NewHashing(embed.Width)
	// The old write path: chunks.embedding only. The compat trigger must put
	// it in space 0, or a worker from before 00200 would write invisible chunks.
	var docID string
	if err := pool.QueryRow(ctx, `INSERT INTO documents (tenant_id, title, source_uri, mime, status)
		VALUES ($1, 'Legacy', 'test://legacy', 'text/markdown', 'ready') RETURNING id`, acme).Scan(&docID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO chunks (tenant_id, document_id, ord, text, embedding)
		VALUES ($1, $2, 0, 'laptop replacement every three years', $3)`,
		acme, docID, pgvector.NewVector(h.EmbedOne("laptop replacement every three years"))); err != nil {
		t.Fatal(err)
	}
	repo := NewRepository(pool, h, WithSpaces(embed.NewDBResolver(pool)))
	got, err := repo.SearchInfo(ctx, Scope{Tenant: acme}, Query{Text: "laptop replacement", Mode: ModeVector})
	if err != nil {
		t.Fatal(err)
	}
	if got.Space != "hashing-v1" || got.MinScore != 0.3 || len(got.Hits) != 1 || *got.Hits[0].VectorScore < 0.5 {
		t.Fatalf("got %+v", got)
	}
}

// TestSmallTenantIsNotStarvedByOthers is ADR-008's failure: an HNSW scan
// keeps ef_search candidates, the tenant filter then drops every one that
// belongs to someone else, and a small tenant beside a big one gets no vector
// hits at all. 5,000 foreign chunks sit right on the query; the small
// tenant's three point the other way. The planner is pushed onto the HNSW
// index (no seq scan, no sort), the path a big table takes on its own.
func TestSmallTenantIsNotStarvedByOthers(t *testing.T) {
	if testing.Short() {
		t.Skip("inserts 5,000 vectors")
	}
	pool := testdb.Open(t)
	small := testdb.Tenant(t, pool, "starve_small")
	big := testdb.Tenant(t, pool, "starve_big")
	ctx := context.Background()

	// The big tenant's chunks: unit vectors around axis 0, written in SQL.
	if _, err := pool.Exec(ctx, `
		WITH d AS (
			INSERT INTO documents (tenant_id, title, source_uri, mime, status)
			VALUES ($1, 'Bulk', 'test://bulk', 'text/markdown', 'ready') RETURNING id
		), c AS (
			INSERT INTO chunks (tenant_id, document_id, ord, text)
			SELECT $1, d.id, g, 'bulk chunk ' || g FROM d, generate_series(1, 5000) g
			RETURNING id
		)
		INSERT INTO chunk_embeddings (chunk_id, space, tenant_id, embedding)
		SELECT c.id, 0, $1, (
			SELECT ('[' || string_agg(CASE WHEN i = 1 THEN '1' ELSE (random() * 0.2 - 0.1)::text END, ',' ORDER BY i) || ']')
			FROM generate_series(1, 768) i WHERE c.id IS NOT NULL
		)::halfvec(768)
		FROM c`, big); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `ANALYZE chunk_embeddings`); err != nil {
		t.Fatal(err)
	}
	mine := [][]float32{neg(axis(0, 11)), neg(axis(0, 12)), neg(axis(0, 13))}
	addDoc(t, pool, small, "Small", 0, []string{"one", "two", "three"}, mine)

	query := axis(0, 99)
	search := func(iterative string) int {
		repo := NewRepository(pool, fixedEmbedder{vecs: map[string][]float32{"anything": query}})
		repo.testGUCs = [][2]string{
			{"enable_seqscan", "off"}, {"enable_sort", "off"}, {"enable_bitmapscan", "off"},
		}
		if iterative != "" {
			repo.testGUCs = append(repo.testGUCs, [2]string{"hnsw.iterative_scan", iterative})
		}
		got, err := repo.SearchInfo(ctx, Scope{Tenant: small}, Query{Text: "anything", Mode: ModeVector, Limit: 5})
		if err != nil {
			t.Fatal(err)
		}
		if got.Degraded {
			t.Fatal("degraded")
		}
		return len(got.Hits)
	}
	// The control: without iterative scan the index path starves, which is
	// what proves the planner really took it.
	if n := search("off"); n == 3 {
		t.Fatalf("control: %d hits without iterative scan; the test did not reach the HNSW path", n)
	}
	if n := search(""); n != 3 {
		t.Fatalf("got %d of the small tenant's 3 chunks with iterative scan, want all 3", n)
	}
}
