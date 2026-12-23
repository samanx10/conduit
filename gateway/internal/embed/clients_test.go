package embed

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The provider clients against httptest servers: no network, no key (A15).

func vec(scale float32, at int) []float32 {
	v := make([]float32, Width)
	v[at] = scale
	return v
}

func TestEmbeddingsURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://embedder:8090":       "http://embedder:8090/v1/embeddings",
		"http://embedder:8090/":      "http://embedder:8090/v1/embeddings",
		"https://api.openai.com/v1":  "https://api.openai.com/v1/embeddings",
		"https://api.openai.com/v1/": "https://api.openai.com/v1/embeddings",
		"http://ollama:11434/v1":     "http://ollama:11434/v1/embeddings",
	} {
		if got := EmbeddingsURL(in); got != want {
			t.Errorf("EmbeddingsURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOpenAIRequestAndResponse(t *testing.T) {
	var got struct {
		Model      string   `json:"model"`
		Input      []string `json:"input"`
		Dimensions int      `json:"dimensions"`
		Format     string   `json:"encoding_format"`
	}
	var auth, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		// Out of order and not unit length: the client must fix both.
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
			{"index": 1, "embedding": vec(3, 1)},
			{"index": 0, "embedding": vec(2, 0)},
		}})
	}))
	defer srv.Close()

	o := OpenAI{BaseURL: srv.URL + "/v1", ModelName: "text-embedding-3-small", APIKey: "sk-test", Dimensions: 768, HTTP: srv.Client()}
	vecs, err := o.Embed(context.Background(), []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/embeddings" || auth != "Bearer sk-test" || got.Model != "text-embedding-3-small" ||
		got.Dimensions != 768 || got.Format != "float" || strings.Join(got.Input, ",") != "a,b" {
		t.Fatalf("request: path=%s auth=%s body=%+v", path, auth, got)
	}
	if vecs[0][0] != 1 || vecs[1][1] != 1 {
		t.Fatalf("vectors not reordered and normalised: %v %v", vecs[0][0], vecs[1][1])
	}

	// The sidecar: no key, no dimensions field.
	got.Dimensions = 0
	sidecar := OpenAI{BaseURL: srv.URL, ModelName: "leaf-ir", HTTP: srv.Client()}
	if _, err := sidecar.Embed(context.Background(), []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if auth != "" || got.Dimensions != 0 {
		t.Fatalf("sidecar request carried auth %q or dimensions %d", auth, got.Dimensions)
	}
}

func TestOpenAIErrorsCarryNoBody(t *testing.T) {
	cases := map[string]struct {
		status   int
		body     any
		rejected bool
		want     string
	}{
		"401":        {status: 401, body: map[string]any{"error": "sk-secret echo"}, rejected: true, want: "provider returned 401"},
		"429":        {status: 429, body: nil, want: "provider returned 429"},
		"wrong dims": {status: 200, body: map[string]any{"data": []map[string]any{{"index": 0, "embedding": []float32{1, 2}}}}, want: "2 dimensions"},
		"count":      {status: 200, body: map[string]any{"data": []map[string]any{}}, want: "0 vectors for 1 inputs"},
		"bad index":  {status: 200, body: map[string]any{"data": []map[string]any{{"index": 4, "embedding": vec(1, 0)}}}, want: "invalid response"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(c.status)
				_ = json.NewEncoder(w).Encode(c.body)
			}))
			defer srv.Close()
			_, err := OpenAI{BaseURL: srv.URL, ModelName: "m", APIKey: "sk-secret", HTTP: srv.Client()}.Embed(context.Background(), []string{"x"})
			if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("err = %v, want %q and no body", err, c.want)
			}
			if Rejected(err) != c.rejected {
				t.Fatalf("Rejected = %v", Rejected(err))
			}
		})
	}
}

func TestOpenAITimeoutAndRedirects(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer slow.Close()
	start := time.Now()
	_, err := OpenAI{BaseURL: slow.URL, ModelName: "m", Timeout: 50 * time.Millisecond, HTTP: GuardedHTTP(true)}.Embed(context.Background(), []string{"x"})
	if err == nil || !strings.Contains(err.Error(), "timed out") || time.Since(start) > time.Second {
		t.Fatalf("err = %v after %s", err, time.Since(start))
	}

	var followed atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Store(true) }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	_, err = OpenAI{BaseURL: redirect.URL, ModelName: "m", APIKey: "k", HTTP: GuardedHTTP(true)}.Embed(context.Background(), []string{"x"})
	if err == nil || followed.Load() {
		t.Fatalf("redirect followed (%v) or no error (%v)", followed.Load(), err)
	}
}

func TestGuardedClientRefusesInternalAddresses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"index": 0, "embedding": vec(1, 0)}}})
	}))
	defer srv.Close()
	_, err := OpenAI{BaseURL: srv.URL, ModelName: "m", APIKey: "k", HTTP: GuardedHTTP(false)}.Embed(context.Background(), []string{"x"})
	if err == nil || !strings.Contains(err.Error(), "internal network") {
		t.Fatalf("a BYOK base URL on loopback must be refused, got %v", err)
	}
	if _, err := (OpenAI{BaseURL: srv.URL, ModelName: "m", HTTP: LocalHTTP}).Embed(context.Background(), []string{"x"}); err != nil {
		t.Fatalf("the operator's EMBEDDER_URL is private by design: %v", err)
	}
}

func TestGeminiRequestBatchesAndNormalises(t *testing.T) {
	var calls atomic.Int32
	var key, path string
	var first map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		key, path = r.Header.Get("x-goog-api-key"), r.URL.Path
		var body struct {
			Requests []map[string]any `json:"requests"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		first = body.Requests[0]
		out := make([]map[string]any, len(body.Requests))
		for i := range out {
			out[i] = map[string]any{"values": vec(5, i%Width)}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"embeddings": out})
	}))
	defer srv.Close()

	texts := make([]string, 150)
	for i := range texts {
		texts[i] = "t"
	}
	g := Gemini{BaseURL: srv.URL, ModelName: "gemini-embedding-001", APIKey: "AIza-test", TaskType: GeminiDocument, HTTP: srv.Client()}
	vecs, err := g.Embed(context.Background(), texts)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || len(vecs) != 150 {
		t.Fatalf("calls=%d vectors=%d, want 2 batches and 150 vectors", calls.Load(), len(vecs))
	}
	if key != "AIza-test" || path != "/v1beta/models/gemini-embedding-001:batchEmbedContents" {
		t.Fatalf("key=%q path=%q", key, path)
	}
	if first["taskType"] != GeminiDocument || first["outputDimensionality"] != float64(768) || first["model"] != "models/gemini-embedding-001" {
		t.Fatalf("request = %v", first)
	}
	if math.Abs(float64(vecs[0][0])-1) > 1e-6 {
		t.Fatalf("not normalised: %v", vecs[0][0])
	}
	if _, err := (Gemini{ModelName: "../x", APIKey: "k"}).Embed(context.Background(), []string{"x"}); err == nil {
		t.Fatal("a model name with a path in it must be refused")
	}
}

type countingQuery struct {
	calls atomic.Int32
	delay time.Duration
	err   error
}

func (c *countingQuery) EmbedQuery(context.Context, string) ([]float32, error) {
	c.calls.Add(1)
	time.Sleep(c.delay)
	if c.err != nil {
		return nil, c.err
	}
	return vec(1, 0), nil
}

func TestCacheCollapsesAndEvicts(t *testing.T) {
	c := NewCache(2)
	inner := &countingQuery{delay: 50 * time.Millisecond}
	q := c.Wrap("1", inner)
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := q.EmbedQuery(context.Background(), "same"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := inner.calls.Load(); n != 1 {
		t.Fatalf("20 concurrent identical queries made %d embedder calls, want 1", n)
	}
	_, _ = q.EmbedQuery(context.Background(), "same")
	if inner.calls.Load() != 1 {
		t.Fatal("a cached query called the embedder again")
	}
	// A second scope is a separate entry: vectors never cross spaces.
	_, _ = c.Wrap("2", inner).EmbedQuery(context.Background(), "same")
	_, _ = q.EmbedQuery(context.Background(), "other")
	if inner.calls.Load() != 3 || c.Len() != 2 {
		t.Fatalf("calls=%d len=%d", inner.calls.Load(), c.Len())
	}
	// "same" in scope 1 was the least recently used of three: evicted.
	_, _ = q.EmbedQuery(context.Background(), "same")
	if inner.calls.Load() != 4 {
		t.Fatal("LRU did not evict the oldest entry")
	}

	failing := &countingQuery{err: unavailable("down", nil)}
	fq := c.Wrap("3", failing)
	for range 2 {
		if _, err := fq.EmbedQuery(context.Background(), "x"); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v", err)
		}
	}
	if failing.calls.Load() != 2 {
		t.Fatal("a failure was cached")
	}
}

func TestCacheReturnsOnCallerCancel(t *testing.T) {
	c := NewCache(10)
	q := c.Wrap("1", &countingQuery{delay: time.Second})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := q.EmbedQuery(ctx, "x"); !errors.Is(err, ErrUnavailable) || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("err = %v after %s", err, time.Since(start))
	}
}

func TestPrefixedAppliesThePrefixAndChecksTheShape(t *testing.T) {
	var seen []string
	e := recordEmbedder{seen: &seen}
	v, err := Prefixed("query: ", e).EmbedQuery(context.Background(), "refund")
	if err != nil || len(v) != Width || seen[0] != "query: refund" {
		t.Fatalf("v=%d err=%v seen=%v", len(v), err, seen)
	}
	if _, err := Prefixed("", recordEmbedder{seen: &seen, short: true}).EmbedQuery(context.Background(), "x"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a wrong-width vector must be unavailable, got %v", err)
	}
	if NormaliseQuery("  refund \n\t window ") != "refund window" {
		t.Fatal("NormaliseQuery")
	}
}

type recordEmbedder struct {
	seen  *[]string
	short bool
}

func (r recordEmbedder) Model() string { return "rec" }
func (r recordEmbedder) Dim() int      { return Width }
func (r recordEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	*r.seen = append(*r.seen, texts...)
	if r.short {
		return [][]float32{{1}}, nil
	}
	return [][]float32{vec(1, 0)}, nil
}

func TestCanaryMatchesTheContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "embedding-leaf-ir.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Canary string `json:"canary"`
		Model  string `json:"model"`
		Items  []struct {
			Text   string    `json:"text"`
			Vector []float32 `json:"vector"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if g.Canary != Canary {
		t.Fatalf("contract canary %q, Go has %q", g.Canary, Canary)
	}
	var fp []float32
	for _, it := range g.Items {
		if it.Text == Canary {
			fp = it.Vector
		}
	}
	if fp == nil {
		t.Fatal("the contract has no vector for the canary")
	}
	if !FingerprintOK(fp, fp) || FingerprintOK(fp, vec(1, 0)) {
		t.Fatal("FingerprintOK")
	}
}
