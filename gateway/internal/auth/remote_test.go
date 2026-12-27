package auth_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samanx10/conduit/gateway/internal/auth"
)

// The web app is down when the gateway starts (in production it is another
// host): NewRemoteKeySet returns at once instead of waiting for it, a
// person's token is refused as "keys unavailable" (503, never accepted
// unverified), and the keys load in the background as soon as it answers.
func TestRemoteKeySetStartsWithoutTheWebApp(t *testing.T) {
	auth.ShortenFirstFetch(t, 20*time.Millisecond, 100*time.Millisecond)
	s := newSigner(t)
	jwks, err := json.Marshal(s.set)
	if err != nil {
		t.Fatal(err)
	}
	var up atomic.Bool
	var fetches atomic.Int32
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetches.Add(1)
		if !up.Load() {
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwks)
	}))
	t.Cleanup(web.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	started := time.Now()
	keys, err := auth.NewRemoteKeySet(ctx, web.URL+"/api/auth/jwks", nil)
	if err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(started); waited > time.Second {
		t.Fatalf("NewRemoteKeySet waited %v for the web app", waited)
	}
	v := auth.NewHumanVerifier(keys, issuer, audience, claim)
	token := s.token(t, nil)
	if _, err := v.Verify(ctx, token); !errors.Is(err, auth.ErrKeysUnavailable) {
		t.Fatalf("a token while the keys are missing: %v", err)
	}
	if v.Ready(ctx) == nil {
		t.Fatal("Ready before any key loaded")
	}
	// It keeps trying, backing off.
	waitFor(t, "three fetches", func() bool { return fetches.Load() >= 3 })
	if _, err := v.Verify(ctx, token); !errors.Is(err, auth.ErrKeysUnavailable) {
		t.Fatalf("a token while the web app still fails: %v", err)
	}

	up.Store(true)
	waitFor(t, "the keys to load", func() bool { return v.Ready(ctx) == nil })
	p, err := v.Verify(ctx, token)
	if err != nil || p.Subject != "user_123" {
		t.Fatalf("after the web app is back: %+v %v", p, err)
	}
	// Loaded keys still refuse what they always refused.
	if _, err := v.Verify(ctx, newSigner(t).token(t, nil)); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("a token signed by another key: %v", err)
	}
}

// A wrong AUTH_JWKS_URL (here a web app that answers with no keys) leaves
// /readyz at 200, so nothing fails a deploy. Once the keys have been missing
// for a while, each failure is an error that names the URL, so it shows up
// where errors are watched rather than as one more warning.
func TestRemoteKeySetMissingForLongIsAnError(t *testing.T) {
	auth.ShortenFirstFetch(t, 10*time.Millisecond, 20*time.Millisecond)
	auth.ShortenFirstFetchStuck(t, 150*time.Millisecond)
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"keys":[]}`))
	}))
	t.Cleanup(web.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	logs := &recorder{}
	url := web.URL + "/api/auth/jwks"
	keys, err := auth.NewRemoteKeySet(ctx, url, slog.New(logs))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "an error", func() bool { return logs.count(slog.LevelError) > 0 })
	first := logs.first(slog.LevelWarn)
	if first == nil || first.attrs["url"] != url || first.attrs["error"] != "the key set is empty" {
		t.Fatalf("the first failures are warnings naming the URL and why: %+v", first)
	}
	e := logs.first(slog.LevelError)
	if e.attrs["url"] != url || e.attrs["error"] != "the key set is empty" || e.attrs["missing_for"] == "" {
		t.Fatalf("the error: %+v", e)
	}
	if v := auth.NewHumanVerifier(keys, issuer, audience, claim); v.Ready(ctx) == nil {
		t.Fatal("Ready with an empty key set")
	}
}

// recorder keeps the records a slog.Logger writes, attributes as strings.
type recorder struct {
	mu      sync.Mutex
	records []record
}

type record struct {
	level slog.Level
	attrs map[string]string
}

func (r *recorder) Enabled(context.Context, slog.Level) bool { return true }
func (r *recorder) WithAttrs([]slog.Attr) slog.Handler       { return r }
func (r *recorder) WithGroup(string) slog.Handler            { return r }

func (r *recorder) Handle(_ context.Context, rec slog.Record) error {
	attrs := map[string]string{}
	rec.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.String()
		return true
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, record{rec.Level, attrs})
	return nil
}

func (r *recorder) count(level slog.Level) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, rec := range r.records {
		if rec.level == level {
			n++
		}
	}
	return n
}

func (r *recorder) first(level slog.Level) *record {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.records {
		if r.records[i].level == level {
			return &r.records[i]
		}
	}
	return nil
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
