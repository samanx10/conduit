package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/lestrrat-go/jwx/v3/jwt"

	"github.com/samanx10/conduit/gateway/internal/answer"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/embed"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/secrets"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/testdb"
	"github.com/samanx10/conduit/gateway/internal/upload"
)

// Handler tests for the knowledge routes against real Postgres: the token is
// verified exactly as in production (static key set instead of the remote
// JWKS), and every test tenant is removed afterwards.

type harness struct {
	srv  http.Handler
	s    *Server
	priv ed25519.PrivateKey
	dir  string
}

// newHarness builds the server; opts adjust its retrieval deps (quota,
// upload limiter, a storage that fails).
func newHarness(t *testing.T, maxUpload int64, opts ...func(*RetrievalDeps)) harness {
	t.Helper()
	pool := testdb.Open(t)
	st, err := store.New(context.Background(), os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	key, _ := jwk.Import(pub)
	_ = key.Set(jwk.KeyIDKey, "k")
	_ = key.Set(jwk.AlgorithmKey, jwa.EdDSA())
	set := jwk.NewSet()
	_ = set.AddKey(key)
	verifier := auth.NewHumanVerifier(auth.StaticKeySet{Set: set}, "iss", "conduit-api", "tenant")

	dir := t.TempDir()
	storage, err := upload.NewLocalStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	box, _ := secrets.New(k)
	keys := answer.NewKeyStore(pool, box)
	repo := retrieval.NewRepository(pool, embed.NewHashing(768))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	deps := RetrievalDeps{
		Storage: storage, MaxUploadBytes: maxUpload, Keys: keys,
		Answers: answer.NewService(repo, keys, 0),
	}
	for _, o := range opts {
		o(&deps)
	}
	s := New(st, verifier, repo, log, nil).WithRetrieval(deps)
	return harness{srv: s.Handler(), s: s, priv: priv, dir: dir}
}

func (h harness) token(t *testing.T, tenant string) string {
	t.Helper()
	return h.tokenAs(t, tenant, "user_1", "admin")
}

func (h harness) tokenAs(t *testing.T, tenant, subject, role string) string {
	t.Helper()
	b := jwt.NewBuilder().Subject(subject).Issuer("iss").Audience([]string{"conduit-api"}).
		IssuedAt(time.Now()).Expiration(time.Now().Add(time.Minute)).Claim("role", role)
	if tenant != "" {
		b = b.Claim("tenant", tenant)
	}
	tok, _ := b.Build()
	key, _ := jwk.Import(h.priv)
	_ = key.Set(jwk.KeyIDKey, "k")
	signed, err := jwt.Sign(tok, jwt.WithKey(jwa.EdDSA(), key))
	if err != nil {
		t.Fatal(err)
	}
	return string(signed)
}

func (h harness) do(t *testing.T, tenant, method, path string, body io.Reader, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	return h.doAs(t, h.token(t, tenant), method, path, body, contentType)
}

func (h harness) doAs(t *testing.T, token, method, path string, body io.Reader, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, body)
	req.Header.Set("Authorization", "Bearer "+token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	h.srv.ServeHTTP(rec, req)
	return rec
}

func multipartFile(t *testing.T, field, name string, content []byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile(field, name)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(content)
	_ = w.Close()
	return &buf, w.FormDataContentType()
}

func TestUpload(t *testing.T) {
	h := newHarness(t, 1<<10)
	pool := testdb.Open(t)
	tenant := testdb.Tenant(t, pool, "upload_http")

	cases := []struct {
		name     string
		tenant   string
		field    string
		filename string
		content  []byte
		want     int
	}{
		{"markdown is queued", tenant, "file", "Expense policy.md", []byte("# Expenses\n\nMeals up to 60 USD."), http.StatusAccepted},
		{"pdf magic is checked", tenant, "file", "report.pdf", []byte("not a pdf"), http.StatusUnsupportedMediaType},
		{"unsupported type", tenant, "file", "deck.pptx", []byte("PK\x03\x04"), http.StatusUnsupportedMediaType},
		{"binary renamed to txt", tenant, "file", "notes.txt", []byte("\x00\x01\x02"), http.StatusUnsupportedMediaType},
		{"too large", tenant, "file", "big.txt", bytes.Repeat([]byte("a"), 2<<10), http.StatusRequestEntityTooLarge},
		{"no file field", tenant, "attachment", "a.md", []byte("# x"), http.StatusBadRequest},
		{"no tenant", "", "file", "a.md", []byte("# x"), http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, ct := multipartFile(t, tc.field, tc.filename, tc.content)
			rec := h.do(t, tc.tenant, http.MethodPost, "/v1/documents", body, ct)
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
		})
	}

	// The accepted upload is listed with its queued job, and only one file was
	// left on disk (rejected uploads are cleaned up).
	rec := h.do(t, tenant, http.MethodGet, "/v1/documents", nil, "")
	var list struct {
		Documents []store.Document `json:"documents"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list.Documents) != 1 || list.Documents[0].Title != "Expense policy" ||
		list.Documents[0].Status != "pending" || *list.Documents[0].JobStatus != "queued" {
		t.Fatalf("documents %+v", list.Documents)
	}
	entries, _ := os.ReadDir(h.dir + "/" + tenant)
	if len(entries) != 1 {
		t.Fatalf("%d files stored, want 1", len(entries))
	}
}

func TestModelKeyIsNeverReturned(t *testing.T) {
	h := newHarness(t, 1<<20)
	pool := testdb.Open(t)
	tenant := testdb.Tenant(t, pool, "key_http")
	const secret = "sk-ant-THIS-MUST-NOT-LEAK-9876"

	put := h.do(t, tenant, http.MethodPut, "/v1/settings/model-key",
		strings.NewReader(`{"provider":"anthropic","api_key":"`+secret+`"}`), "application/json")
	get := h.do(t, tenant, http.MethodGet, "/v1/settings/model-key", nil, "")
	for name, rec := range map[string]*httptest.ResponseRecorder{"PUT": put, "GET": get} {
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status %d: %s", name, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "MUST-NOT-LEAK") {
			t.Fatalf("%s response contains the key: %s", name, rec.Body)
		}
		var info answer.KeyInfo
		_ = json.Unmarshal(rec.Body.Bytes(), &info)
		if !info.Configured || info.Last4 != "9876" || info.Provider != "anthropic" {
			t.Fatalf("%s info %+v", name, info)
		}
	}

	// Another tenant sees nothing.
	other := testdb.Tenant(t, pool, "key_other")
	rec := h.do(t, other, http.MethodGet, "/v1/settings/model-key", nil, "")
	if strings.Contains(rec.Body.String(), "9876") {
		t.Fatalf("another tenant sees the key: %s", rec.Body)
	}

	bad := h.do(t, tenant, http.MethodPut, "/v1/settings/model-key",
		strings.NewReader(`{"provider":"mistral","api_key":"`+secret+`"}`), "application/json")
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("bad provider status %d", bad.Code)
	}

	del := h.do(t, tenant, http.MethodDelete, "/v1/settings/model-key", nil, "")
	if del.Code != http.StatusNoContent {
		t.Fatalf("delete status %d", del.Code)
	}
	get = h.do(t, tenant, http.MethodGet, "/v1/settings/model-key", nil, "")
	if strings.Contains(get.Body.String(), `"configured":true`) {
		t.Fatalf("still configured after delete: %s", get.Body)
	}
}

func TestSearchModesAndDebugShape(t *testing.T) {
	h := newHarness(t, 1<<20)
	pool := testdb.Open(t)
	tenant := testdb.Tenant(t, pool, "debug_http")

	for _, mode := range []string{"", "vector", "keyword", "hybrid"} {
		rec := h.do(t, tenant, http.MethodPost, "/v1/search",
			strings.NewReader(`{"query":"refund","mode":"`+mode+`"}`), "application/json")
		if rec.Code != http.StatusOK {
			t.Fatalf("mode %q: status %d %s", mode, rec.Code, rec.Body)
		}
	}
	rec := h.do(t, tenant, http.MethodPost, "/v1/search", strings.NewReader(`{"query":"refund","mode":"bm25"}`), "application/json")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown mode status %d", rec.Code)
	}
	rec = h.do(t, tenant, http.MethodPost, "/v1/search/debug", strings.NewReader(`{"query":"refund policy"}`), "application/json")
	var dbg map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &dbg)
	for _, k := range []string{"vector", "keyword", "fused", "reranked", "rrf_k", "reranker", "keyword_query"} {
		if _, ok := dbg[k]; !ok {
			t.Fatalf("debug response lacks %q: %s", k, rec.Body)
		}
	}
	if dbg["reranker"] != "off" || dbg["reranked"] != nil {
		t.Fatalf("reranker must be off by default: %s", rec.Body)
	}
	rec = h.do(t, "", http.MethodPost, "/v1/search/debug", strings.NewReader(`{"query":"refund"}`), "application/json")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("no tenant: status %d", rec.Code)
	}

	// An empty tenant gets a refusal from the fake, not an error.
	rec = h.do(t, tenant, http.MethodPost, "/v1/answer", strings.NewReader(`{"question":"What is the refund window?"}`), "application/json")
	var res answer.Result
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if rec.Code != http.StatusOK || !res.Refused || res.Model != "fake" {
		t.Fatalf("answer %d %+v", rec.Code, res)
	}
}
