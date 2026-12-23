package embed

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pgvector/pgvector-go"

	"github.com/samanx10/conduit/gateway/internal/testdb"
)

func TestLoadSpacesReadsTheSeededRows(t *testing.T) {
	pool := testdb.Open(t)
	spaces, err := LoadSpaces(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	h, leaf := spaces[SpaceHashing], spaces[SpaceLeafIR]
	if h.Name != "hashing-v1" || h.Provider != ProviderHashing || h.MinEvidenceScore != 0.3 || h.MinCoverage != 0.5 {
		t.Fatalf("space 0 = %+v", h)
	}
	if leaf.Provider != ProviderLocal || leaf.Model != "MongoDB/mdbr-leaf-ir@4262131b32c3182bd06e67e92ae69d7bd66e0c5c" ||
		leaf.QueryPrefix != "Represent this sentence for searching relevant passages: " || leaf.Dim != Width {
		t.Fatalf("space 1 = %+v", leaf)
	}
	if spaces[SpaceOpenAI].Provider != ProviderOpenAI || spaces[SpaceGemini].Provider != ProviderGemini {
		t.Fatal("BYOK spaces missing")
	}
}

func TestResolveFollowsTheTenantAndTheDefault(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := testdb.Tenant(t, pool, "resolve")
	r := NewDBResolver(pool)

	got, err := r.Resolve(ctx, tenant)
	if err != nil || got.Space.ID != SpaceHashing {
		t.Fatalf("a tenant with no choice is on the default (0): %+v %v", got.Space, err)
	}
	// Unknown tenants (no row yet) resolve too: the default.
	if got, err := r.Resolve(ctx, "no_such_tenant_resolve"); err != nil || got.Space.ID != SpaceHashing {
		t.Fatalf("%+v %v", got.Space, err)
	}
	v, err := got.Query.EmbedQuery(ctx, "refund window")
	if err != nil || len(v) != Width {
		t.Fatalf("hashing query: %v", err)
	}

	if _, err := pool.Exec(ctx, `UPDATE tenants SET embedding_space = 1, embedding_space_next = 2 WHERE id = $1`, tenant); err != nil {
		t.Fatal(err)
	}
	ts, err := TenantSpaceIDs(ctx, pool, tenant)
	if err != nil || ts.Active != SpaceLeafIR || ts.Next == nil || *ts.Next != SpaceOpenAI {
		t.Fatalf("tenant spaces = %+v %v", ts, err)
	}
	got, err = r.Resolve(ctx, tenant)
	if err != nil || got.Space.ID != SpaceLeafIR {
		t.Fatalf("%+v %v", got.Space, err)
	}
	// No EMBEDDER_URL: the space resolves, its queries are unavailable.
	if _, err := got.Query.EmbedQuery(ctx, "x"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}

	if _, err := pool.Exec(ctx, `UPDATE tenants SET embedding_space = 3, embedding_space_next = NULL WHERE id = $1`, tenant); err != nil {
		t.Fatal(err)
	}
	got, _ = r.Resolve(ctx, tenant)
	if _, err := got.Query.EmbedQuery(ctx, "x"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("BYOK off: err = %v", err)
	}
}

// sidecar answers like embedder/ for one model, with a fixed vector.
func sidecar(t *testing.T, model string, out []float32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Model != model {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		data := make([]map[string]any, len(body.Input))
		for i := range data {
			data[i] = map[string]any{"index": i, "embedding": out}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLocalQueriesUseThePinnedModelAndThePrefix(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := testdb.Tenant(t, pool, "local")
	if _, err := pool.Exec(ctx, `UPDATE tenants SET embedding_space = 1 WHERE id = $1`, tenant); err != nil {
		t.Fatal(err)
	}
	r := NewDBResolver(pool)
	spaces, _ := r.Spaces(ctx)
	srv := sidecar(t, spaces[SpaceLeafIR].Model, vec(1, 7))
	r.Local = OpenAI{BaseURL: srv.URL, ModelName: "leaf-ir", HTTP: LocalHTTP}

	got, err := r.Resolve(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	v, err := got.Query.EmbedQuery(ctx, "refund window")
	if err != nil || v[7] != 1 {
		t.Fatalf("v=%v err=%v", v != nil, err)
	}
	if r.Cache.Len() != 1 {
		t.Fatal("a local query is cached")
	}
	// A sidecar serving another revision answers 404: unavailable, not wrong.
	r.Local = OpenAI{BaseURL: sidecar(t, "MongoDB/mdbr-leaf-ir@other", vec(1, 7)).URL, HTTP: LocalHTTP}
	r.Cache = NewCache(10)
	got, _ = r.Resolve(ctx, tenant)
	if _, err := got.Query.EmbedQuery(ctx, "refund window"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckLocalComparesTheFingerprint(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	r := NewDBResolver(pool)
	spaces, _ := r.Spaces(ctx)
	leaf := spaces[SpaceLeafIR]

	if err := r.CheckLocal(ctx, leaf); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no EMBEDDER_URL: %v", err)
	}
	r.Local = OpenAI{BaseURL: "http://127.0.0.1:1", HTTP: LocalHTTP}
	if err := r.CheckLocal(ctx, leaf); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unreachable: %v", err)
	}
	r.Local = OpenAI{BaseURL: sidecar(t, leaf.Model, vec(1, 3)).URL, HTTP: LocalHTTP}
	leaf.Fingerprint = nil
	if err := r.CheckLocal(ctx, leaf); err != nil {
		t.Fatalf("no fingerprint stored yet: %v", err)
	}
	leaf.Fingerprint = vec(1, 3)
	if err := r.CheckLocal(ctx, leaf); err != nil {
		t.Fatalf("matching: %v", err)
	}
	leaf.Fingerprint = vec(1, 4)
	if err := r.CheckLocal(ctx, leaf); !errors.Is(err, ErrFingerprint) {
		t.Fatalf("mismatch: %v", err)
	}

	// And the stored column reads back as a vector. (Space 8 is this test's
	// own, so a real fingerprint on space 1 in a dev database stays put.)
	if _, err := pool.Exec(ctx, `
		INSERT INTO embedding_spaces (id, name, provider, model, dim, min_evidence_score, fingerprint)
		VALUES (8, 'test-fingerprint-8', 'local', 'x', 768, 0.5, $1)`, pgvector.NewHalfVector(vec(1, 3))); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM embedding_spaces WHERE id = 8`) })
	reloaded, err := LoadSpaces(ctx, pool)
	if err != nil || len(reloaded[8].Fingerprint) != Width || reloaded[8].Fingerprint[3] != 1 {
		t.Fatalf("fingerprint read back: %v", err)
	}
}
