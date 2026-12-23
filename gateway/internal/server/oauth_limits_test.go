package server

// Unit tests that need no database: they stop before any store call.

import (
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/ratelimit"
)

func TestWriteJSONRefusesUnencodable(t *testing.T) {
	rec := httptest.NewRecorder()
	writeJSON(rec, http.StatusOK, map[string]any{"score": math.NaN()})
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"detail"`) {
		t.Fatalf("got %d %q, want 500 with a detail", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	writeJSON(rec, http.StatusCreated, map[string]any{"ok": true})
	if rec.Code != http.StatusCreated || strings.TrimSpace(rec.Body.String()) != `{"ok":true}` {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
}

func TestTokenEndpointIsMeteredAndCapped(t *testing.T) {
	key, err := auth.GenerateAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	s := New(nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	s.SetGovernance(&Governance{
		Tokens:       auth.NewAgentTokens(key, "conduit-gateway", "conduit", 5*time.Minute),
		Key:          key,
		MCP:          http.NotFoundHandler(),
		TokenLimiter: ratelimit.NewMemory(),
		TokenLimit:   ratelimit.Limit{PerMinute: 1, Burst: 1},
		HashSlots:    1,
	})
	s.hashSlots <- struct{}{} // every slot busy: the next check that gets past the limits must wait
	h := s.Handler()

	post := func(ip, clientID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/oauth/token",
			strings.NewReader("grant_type=client_credentials&client_id="+clientID+"&client_secret=cs_x"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Forwarded-For", "203.0.113.9") // ignored: TrustProxy is off
		req.RemoteAddr = ip + ":40000"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	expect := func(rec *httptest.ResponseRecorder, status int, what string) {
		t.Helper()
		if rec.Code != status || rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), `"error"`) {
			t.Fatalf("%s: got %d retry-after=%q %q", what, rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
		}
	}
	expect(post("192.0.2.1", "agt_a"), http.StatusServiceUnavailable, "cap full")
	// Only failed attempts charge the IP (CBE-15): another agent behind the
	// same address gets past the limits and waits for a slot like anyone.
	expect(post("192.0.2.1", "agt_b"), http.StatusServiceUnavailable, "same IP, another client")
	expect(post("192.0.2.2", "agt_a"), http.StatusTooManyRequests, "same client_id from a new IP")
	expect(post("192.0.2.3", "agt_c"), http.StatusServiceUnavailable, "fresh IP and client, cap still full")
}

func TestClientIPTrustsProxyOnlyWhenTold(t *testing.T) {
	req := httptest.NewRequest("POST", "/oauth/token", nil)
	req.RemoteAddr = "10.0.0.5:1234"
	req.Header.Add("X-Forwarded-For", "6.6.6.6, 198.51.100.7")
	if got := clientIP(req, false); got != "10.0.0.5" {
		t.Fatalf("untrusted: %q", got)
	}
	if got := clientIP(req, true); got != "198.51.100.7" {
		t.Fatalf("trusted proxy: %q", got)
	}
}
