package server_test

// Probes, request ids and /metrics (Phase 8 W1 items 8 and 9).

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/redis/go-redis/v9"

	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/obs"
	"github.com/samanx10/conduit/gateway/internal/server"
	"github.com/samanx10/conduit/gateway/internal/store"
)

func keySet(t *testing.T, withKey bool) auth.StaticKeySet {
	t.Helper()
	set := jwk.NewSet()
	if withKey {
		pub, _, _ := ed25519.GenerateKey(rand.Reader)
		k, err := jwk.Import(pub)
		if err != nil {
			t.Fatal(err)
		}
		_ = set.AddKey(k)
	}
	return auth.StaticKeySet{Set: set}
}

// probeServer is a gateway with only the probes' dependencies; configure
// runs before it serves.
func probeServer(t *testing.T, keys auth.StaticKeySet, configure func(*server.Server)) string {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set")
	}
	st, err := store.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	api := server.New(st, auth.NewHumanVerifier(keys, "http://issuer.test", "conduit-api", "tenant"), nil, log, nil)
	if configure != nil {
		configure(api)
	}
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)
	return srv.URL
}

func get(t *testing.T, url string, header map[string]string) (*http.Response, map[string]any, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	body := map[string]any{}
	_ = json.Unmarshal(raw, &body)
	return resp, body, string(raw)
}

func TestReadyzWithRedisDown(t *testing.T) {
	// Nothing listens on port 1: every PING fails fast.
	down := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 200 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { _ = down.Close() })
	url := probeServer(t, keySet(t, true), func(s *server.Server) {
		s.AddReadyCheck("redis", server.CachedCheck(2*time.Second, func(ctx context.Context) error { return down.Ping(ctx).Err() }))
	})

	for _, path := range []string{"/readyz", "/healthz"} {
		resp, body, raw := get(t, url+path, nil)
		if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("%s: %d %s", path, resp.StatusCode, raw)
		}
		checks, _ := body["checks"].(map[string]any)
		if body["status"] != "degraded" || checks["redis"] != "failing" || checks["database"] != "ok" || checks["signing_keys"] != "ok" {
			t.Fatalf("%s: %s", path, raw)
		}
		if strings.Contains(raw, "127.0.0.1:1") || strings.Contains(raw, "refused") {
			t.Fatalf("%s told an anonymous caller why: %s", path, raw)
		}
	}
	// Liveness does not depend on anything: restarting would not bring Redis back.
	if resp, body, _ := get(t, url+"/livez", nil); resp.StatusCode != 200 || body["status"] != "ok" {
		t.Fatalf("livez: %d %v", resp.StatusCode, body)
	}
}

func TestReadyzAllUp(t *testing.T) {
	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		t.Skip("REDIS_URL not set")
	}
	opts, err := redis.ParseURL(redisURL)
	if err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(opts)
	t.Cleanup(func() { _ = rdb.Close() })
	url := probeServer(t, keySet(t, true), func(s *server.Server) {
		s.AddReadyCheck("redis", func(ctx context.Context) error { return rdb.Ping(ctx).Err() })
		s.AddReadyCheck("embedder", func(context.Context) error { return nil })
	})
	resp, body, raw := get(t, url+"/readyz", nil)
	checks, _ := body["checks"].(map[string]any)
	if resp.StatusCode != 200 || body["status"] != "ok" || checks["redis"] != "ok" || checks["embedder"] != "ok" {
		t.Fatalf("readyz: %d %s", resp.StatusCode, raw)
	}
}

// A degraded dependency (the embedder) is reported but keeps the 200: the
// gateway still serves every request, search keyword-only.
func TestReadyzDegradedStaysReady(t *testing.T) {
	url := probeServer(t, keySet(t, true), func(s *server.Server) {
		s.AddReadyCheck("embedder", func(context.Context) error {
			return fmt.Errorf("%w: embedder unreachable", server.ErrDegraded)
		})
		s.AddReadyCheck("broken", func(context.Context) error { return errors.New("down") })
	})
	resp, body, raw := get(t, url+"/readyz", nil)
	checks, _ := body["checks"].(map[string]any)
	if resp.StatusCode != 503 || checks["embedder"] != "degraded" || checks["broken"] != "failing" {
		t.Fatalf("readyz with a degraded and a failing check: %d %s", resp.StatusCode, raw)
	}
	url = probeServer(t, keySet(t, true), func(s *server.Server) {
		s.AddReadyCheck("embedder", func(context.Context) error {
			return fmt.Errorf("%w: embedder unreachable", server.ErrDegraded)
		})
	})
	resp, body, raw = get(t, url+"/readyz", nil)
	checks, _ = body["checks"].(map[string]any)
	if resp.StatusCode != 200 || body["status"] != "ok" || checks["embedder"] != "degraded" {
		t.Fatalf("readyz with only a degraded check: %d %s", resp.StatusCode, raw)
	}
}

// Without the web app's signing keys the gateway stays ready, and says so:
// agents and API keys don't need them (people's requests answer 503).
func TestReadyzWithoutSigningKeys(t *testing.T) {
	url := probeServer(t, keySet(t, false), nil)
	resp, body, raw := get(t, url+"/readyz", nil)
	if checks, _ := body["checks"].(map[string]any); resp.StatusCode != 200 || body["status"] != "ok" || checks["signing_keys"] != "degraded" {
		t.Fatalf("readyz with an empty key set: %d %s", resp.StatusCode, raw)
	}
}

func TestCachedCheck(t *testing.T) {
	calls := 0
	check := server.CachedCheck(time.Hour, func(context.Context) error {
		calls++
		return errors.New("down")
	})
	for range 5 {
		if err := check(context.Background()); err == nil {
			t.Fatal("cached failure lost")
		}
	}
	if calls != 1 {
		t.Fatalf("%d calls in one ttl", calls)
	}
}

func TestRequestIDOnEveryResponse(t *testing.T) {
	url := probeServer(t, keySet(t, true), nil)
	resp, _, _ := get(t, url+"/livez", map[string]string{"X-Request-Id": "req-from-web-1"})
	if got := resp.Header.Get("X-Request-Id"); got != "req-from-web-1" {
		t.Fatalf("echoed %q", got)
	}
	resp, _, _ = get(t, url+"/v1/agents", nil) // a 401 gets one too
	if got := resp.Header.Get("X-Request-Id"); resp.StatusCode != 401 || len(got) != 32 {
		t.Fatalf("401: %d id %q", resp.StatusCode, got)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	off := probeServer(t, keySet(t, true), nil)
	if resp, _, _ := get(t, off+"/metrics", nil); resp.StatusCode != 404 {
		t.Fatalf("metrics with no token outside dev: %d", resp.StatusCode)
	}

	guarded := probeServer(t, keySet(t, true), func(s *server.Server) { s.WithMetrics("scrape-me", false) })
	if resp, _, _ := get(t, guarded+"/metrics", nil); resp.StatusCode != 401 {
		t.Fatalf("metrics without the token: %d", resp.StatusCode)
	}
	if resp, _, _ := get(t, guarded+"/metrics", map[string]string{"Authorization": "Bearer wrong"}); resp.StatusCode != 401 {
		t.Fatalf("metrics with a wrong token: %d", resp.StatusCode)
	}
	before := obs.HTTPRequests.Value("GET /livez", "200")
	get(t, guarded+"/livez", nil)
	resp, _, raw := get(t, guarded+"/metrics", map[string]string{"Authorization": "Bearer scrape-me"})
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("metrics: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	for _, want := range []string{"# TYPE conduit_tool_calls_total counter", "# TYPE conduit_pipeline_stage_seconds histogram",
		"# TYPE conduit_dependency_errors_total counter", `conduit_http_requests_total{route="GET /livez",code="200"}`} {
		if !strings.Contains(raw, want) {
			t.Errorf("metrics lack %q", want)
		}
	}
	if obs.HTTPRequests.Value("GET /livez", "200") != before+1 {
		t.Error("request not counted under its route pattern")
	}

	dev := probeServer(t, keySet(t, true), func(s *server.Server) { s.WithMetrics("", true) })
	if resp, _, _ := get(t, dev+"/metrics", nil); resp.StatusCode != 200 {
		t.Fatalf("metrics in dev: %d", resp.StatusCode)
	}
}
