package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/secrets"
	"github.com/samanx10/conduit/gateway/internal/testdb"
)

var admin = adminlog.Actor{ID: "user_admin", Name: "Ada Admin"}

func readyDoc(t *testing.T, pool *pgxpool.Pool, tenant, title, status string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO documents (tenant_id, title, source_uri, mime, status)
		VALUES ($1, $2, $3, 'text/markdown', $4) RETURNING id`,
		tenant, title, "test://"+tenant+"/"+title, status).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func newSettings(t *testing.T, pool *pgxpool.Pool) *Settings {
	t.Helper()
	key := bytes.Repeat([]byte{7}, 32)
	box, err := secrets.New(key)
	if err != nil {
		t.Fatal(err)
	}
	res := NewDBResolver(pool)
	keys := NewKeys(pool, box, true, time.Second)
	res.BYOK, res.AllowBYOK = keys, true
	return NewSettings(pool, res, keys, true, true)
}

func lastAction(t *testing.T, pool *pgxpool.Pool, tenant string) adminlog.Stored {
	t.Helper()
	evs, err := adminlog.Recent(context.Background(), pool, tenant, 1)
	if err != nil || len(evs) == 0 {
		t.Fatalf("no admin event: %v", err)
	}
	return evs[0]
}

func TestSwitchingQueuesAReembedAndKeepsSearchOnTheOldSpace(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := testdb.Tenant(t, pool, "switch")
	readyDoc(t, pool, tenant, "a", "ready")
	readyDoc(t, pool, tenant, "b", "ready")
	readyDoc(t, pool, tenant, "pending", "pending")
	s := newSettings(t, pool)

	st, err := s.Get(ctx, tenant)
	if err != nil || st.Active.Name != "hashing-v1" || st.Next != nil || len(st.Spaces) != 4 {
		t.Fatalf("status = %+v, %v", st, err)
	}
	st, err = s.Put(ctx, tenant, admin, Change{Space: "leaf-ir-768"})
	if err != nil {
		t.Fatal(err)
	}
	if st.Active.Name != "hashing-v1" || st.Next == nil || st.Next.Name != "leaf-ir-768" {
		t.Fatalf("after switch: %+v", st)
	}
	if p := st.Reembed; p == nil || p.Total != 2 || p.Queued != 2 {
		t.Fatalf("progress = %+v, want 2 queued (ready documents only)", st.Reembed)
	}
	ts, _ := TenantSpaceIDs(ctx, pool, tenant)
	if ts.Active != SpaceHashing {
		t.Fatalf("search must stay on the old space until the flip: %+v", ts)
	}
	if ev := lastAction(t, pool, tenant); ev.Action != ActionSpaceSet || ev.Detail["to"] != "leaf-ir-768" || ev.Detail["documents"] != float64(2) {
		t.Fatalf("admin event = %+v", ev)
	}

	// Again: nothing new is queued; a failed document is retried.
	if _, err := pool.Exec(ctx, `UPDATE reembed_jobs SET status = 'failed', last_error = 'boom' WHERE tenant_id = $1 AND id = (SELECT min(id) FROM reembed_jobs WHERE tenant_id = $1)`, tenant); err != nil {
		t.Fatal(err)
	}
	if st, _ = s.Get(ctx, tenant); st.Reembed.Failed != 1 || st.Reembed.LastError == nil || *st.Reembed.LastError != "boom" {
		t.Fatalf("progress = %+v", st.Reembed)
	}
	st, err = s.Put(ctx, tenant, admin, Change{Space: "leaf-ir-768"})
	if err != nil || st.Reembed.Total != 2 || st.Reembed.Queued != 2 || st.Reembed.Failed != 0 {
		t.Fatalf("retry: %+v %v", st.Reembed, err)
	}

	// Choosing the active space cancels: jobs and half-written vectors go.
	var chunk int64
	if err := pool.QueryRow(ctx, `INSERT INTO chunks (tenant_id, document_id, ord, text)
		SELECT $1, id, 0, 'x' FROM documents WHERE tenant_id = $1 AND title = 'a' RETURNING id`, tenant).Scan(&chunk); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO chunk_embeddings (chunk_id, space, tenant_id, embedding)
		VALUES ($1, 1, $2, array_fill(0.036, ARRAY[768])::halfvec)`, chunk, tenant); err != nil {
		t.Fatal(err)
	}
	st, err = s.Put(ctx, tenant, admin, Change{Space: "hashing-v1"})
	if err != nil || st.Next != nil || st.Reembed != nil {
		t.Fatalf("cancel: %+v %v", st, err)
	}
	var jobs, vecs int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM reembed_jobs WHERE tenant_id = $1`, tenant).Scan(&jobs)
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM chunk_embeddings WHERE tenant_id = $1 AND space = 1`, tenant).Scan(&vecs)
	if jobs != 0 || vecs != 0 {
		t.Fatalf("after cancel: %d jobs, %d space-1 vectors", jobs, vecs)
	}
	if ev := lastAction(t, pool, tenant); ev.Action != ActionReembedCancel {
		t.Fatalf("admin event = %+v", ev)
	}
}

func TestAnEmptyWorkspaceSwitchesAtOnce(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := testdb.Tenant(t, pool, "empty")
	s := newSettings(t, pool)
	st, err := s.Put(ctx, tenant, admin, Change{Space: "leaf-ir-768"})
	if err != nil || st.Active.Name != "leaf-ir-768" || st.Next != nil {
		t.Fatalf("%+v %v", st, err)
	}
	if _, err := s.Put(ctx, tenant, admin, Change{Space: "nope"}); !isInvalid(err) {
		t.Fatalf("unknown space: %v", err)
	}
	// No local embedder on this gateway: the space is offered, not choosable.
	s.LocalConfigured = false
	if _, err := s.Put(ctx, tenant, admin, Change{Space: "hashing-v1"}); err != nil {
		t.Fatal(err)
	}
	st, _ = s.Get(ctx, tenant)
	for _, sp := range st.Spaces {
		if sp.Name == "leaf-ir-768" && (sp.Available || !strings.Contains(sp.Reason, "EMBEDDER_URL")) {
			t.Fatalf("leaf-ir must be unavailable without EMBEDDER_URL: %+v", sp)
		}
	}
	if _, err := s.Put(ctx, tenant, admin, Change{Space: "leaf-ir-768"}); !isInvalid(err) {
		t.Fatalf("switch without an embedder: %v", err)
	}
}

func isInvalid(err error) bool {
	var bad ErrInvalid
	return errors.As(err, &bad)
}

func TestBYOKNeedsConsentAndAKeyAndStaysSealed(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := testdb.Tenant(t, pool, "byok")
	readyDoc(t, pool, tenant, "a", "ready")
	s := newSettings(t, pool)

	if _, err := s.Put(ctx, tenant, admin, Change{Space: "openai-768"}); !isInvalid(err) || !strings.Contains(err.Error(), "confirm_external") {
		t.Fatalf("no consent: %v", err)
	}
	if _, err := s.Put(ctx, tenant, admin, Change{Space: "openai-768", ConfirmExternal: true}); !isInvalid(err) || !strings.Contains(err.Error(), "key") {
		t.Fatalf("no key: %v", err)
	}
	if _, err := s.Put(ctx, tenant, admin, Change{Space: "openai-768", ConfirmExternal: true,
		Key: &KeyInput{Provider: "openai", APIKey: "short"}}); !isInvalid(err) {
		t.Fatalf("short key: %v", err)
	}

	var sent struct {
		Model      string `json:"model"`
		Dimensions int    `json:"dimensions"`
	}
	var auth string
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&sent)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"index": 0, "embedding": vec(1, 2)}}})
	}))
	defer provider.Close()

	st, err := s.Put(ctx, tenant, admin, Change{Space: "openai-768", ConfirmExternal: true,
		Key: &KeyInput{Provider: "openai", APIKey: "sk-test-12345678", BaseURL: provider.URL + "/v1", Model: "text-embedding-3-large"}})
	if err != nil {
		t.Fatal(err)
	}
	if st.Next == nil || st.Next.Name != "openai-768" || !st.Next.External || !st.Key.Configured || st.Key.Last4 != "5678" || !st.Key.SendDimensions {
		t.Fatalf("status = %+v", st)
	}
	// The key is sealed, bound to this tenant and to its purpose.
	var sealed []byte
	_ = pool.QueryRow(ctx, `SELECT key_sealed FROM tenant_embedding_keys WHERE tenant_id = $1`, tenant).Scan(&sealed)
	if bytes.Contains(sealed, []byte("sk-test")) {
		t.Fatal("key stored in the clear")
	}
	if _, err := s.keys.box.Open(sealed, []byte(tenant)); err == nil {
		t.Fatal("an embeddings key must not open as an answer-model key")
	}

	// The query path uses it, with dimensions 768.
	e, _, err := s.keys.QueryEmbedder(ctx, tenant, Space{ID: SpaceOpenAI, Provider: ProviderOpenAI})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Embed(ctx, []string{"q"}); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer sk-test-12345678" || sent.Model != "text-embedding-3-large" || sent.Dimensions != 768 {
		t.Fatalf("provider saw auth=%q body=%+v", auth, sent)
	}

	// While the provider is in use only its key may change, and it can't go.
	if _, err := s.Put(ctx, tenant, admin, Change{Space: "openai-768", Key: &KeyInput{Provider: "openai",
		APIKey: "sk-other-0000", BaseURL: provider.URL + "/v1", Model: "text-embedding-3-small"}}); !isInvalid(err) {
		t.Fatalf("model change in use: %v", err)
	}
	if _, err := s.Put(ctx, tenant, admin, Change{Space: "openai-768", Key: &KeyInput{Provider: "openai",
		APIKey: "sk-rotated-9999", BaseURL: provider.URL + "/v1", Model: "text-embedding-3-large"}}); err != nil {
		t.Fatalf("key rotation: %v", err)
	}
	if ev := lastAction(t, pool, tenant); ev.Action != ActionKeySet || ev.Detail["key_last4"] != "9999" || strings.Contains(ev.Detail["base_url"].(string), "sk-") {
		t.Fatalf("admin event = %+v", ev)
	}
	if err := s.DeleteKey(ctx, tenant, admin); !errors.Is(err, ErrKeyInUse) {
		t.Fatalf("delete in use: %v", err)
	}
	if _, err := s.Put(ctx, tenant, admin, Change{Space: "hashing-v1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteKey(ctx, tenant, admin); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Get(ctx, tenant); st.Key.Configured {
		t.Fatal("key still there")
	}
	if ev := lastAction(t, pool, tenant); ev.Action != ActionKeyClear {
		t.Fatalf("admin event = %+v", ev)
	}

	// The operator's kill switch.
	s.AllowBYOK = false
	if _, err := s.Put(ctx, tenant, admin, Change{Space: "gemini-768", ConfirmExternal: true,
		Key: &KeyInput{Provider: "gemini", APIKey: "AIza-12345678"}}); !isInvalid(err) {
		t.Fatalf("BYOK off: %v", err)
	}
}

func TestSpacesInUse(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := testdb.Tenant(t, pool, "inuse")
	if _, err := pool.Exec(ctx, `UPDATE tenants SET embedding_space = 0, embedding_space_next = 3 WHERE id = $1`, tenant); err != nil {
		t.Fatal(err)
	}
	used, err := SpacesInUse(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	has := map[int16]bool{}
	for _, id := range used {
		has[id] = true
	}
	if !has[0] || !has[3] {
		t.Fatalf("used = %v", used)
	}
}

// The gateway runs as conduit_gateway_login, not the owner: retrying a
// switch's failed documents must work with exactly the runtime grants (00205).
func TestRetryingFailedDocumentsAsTheGatewayLogin(t *testing.T) {
	owner := testdb.Open(t)
	gw := testdb.Login(t, owner, "conduit_gateway")
	ctx := context.Background()
	tenant := testdb.Tenant(t, owner, "retry")
	readyDoc(t, owner, tenant, "a", "ready")
	readyDoc(t, owner, tenant, "b", "ready")
	s := newSettings(t, gw)

	if _, err := s.Put(ctx, tenant, admin, Change{Space: "leaf-ir-768"}); err != nil {
		t.Fatalf("switch as the gateway login: %v", err)
	}
	if _, err := owner.Exec(ctx, `UPDATE reembed_jobs SET status = 'failed', attempts = 3, last_error = 'boom' WHERE tenant_id = $1`, tenant); err != nil {
		t.Fatal(err)
	}
	st, err := s.Put(ctx, tenant, admin, Change{Space: "leaf-ir-768"})
	if err != nil {
		t.Fatalf("retry as the gateway login: %v", err)
	}
	if st.Reembed == nil || st.Reembed.Queued != 2 || st.Reembed.Failed != 0 {
		t.Fatalf("after retry: %+v", st.Reembed)
	}
	var attempts int
	if err := owner.QueryRow(ctx, `SELECT max(attempts) FROM reembed_jobs WHERE tenant_id = $1`, tenant).Scan(&attempts); err != nil || attempts != 0 {
		t.Fatalf("attempts after retry: %d, %v", attempts, err)
	}
	// Cancel as well: the gateway deletes the queued jobs and the half-written space.
	if _, err := s.Put(ctx, tenant, admin, Change{Space: "hashing-v1"}); err != nil {
		t.Fatalf("cancel as the gateway login: %v", err)
	}
}
