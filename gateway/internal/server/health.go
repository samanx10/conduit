package server

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/obs"
)

// Probes. /livez says the process is up and serving HTTP: restart it if not.
// /readyz says it can serve a request end to end: Postgres answers, Redis
// answers (rate limits fail closed without it), and whatever else was added
// with AddReadyCheck (the embedder, when it is a service of its own). A load
// balancer sends traffic only while /readyz is 200. /healthz is /readyz, for
// the probes and scripts that already use it.
//
// The web app's signing keys are reported ("signing_keys") but only as
// degraded when missing: agents (/mcp, /oauth/token) and API keys don't need
// them, so a web app that is down must not take the gateway out of service.
// People's requests answer 503 until the keys load.

// ReadyCheck reports whether one dependency can serve traffic; nil is ready.
// It gets a context that ends after readyTimeout. An error that wraps
// ErrDegraded reports the dependency as "degraded" without taking the
// gateway out of service: the gateway still answers every request, with
// less (search without its embedder runs keyword-only).
type ReadyCheck func(ctx context.Context) error

// ErrDegraded marks a ReadyCheck failure that /readyz reports but that does
// not make it 503.
var ErrDegraded = errors.New("degraded")

type namedCheck struct {
	name  string
	check ReadyCheck
}

const readyTimeout = 2 * time.Second

// AddReadyCheck adds a dependency to /readyz. Call it before Handler serves.
func (s *Server) AddReadyCheck(name string, check ReadyCheck) {
	s.ready = append(s.ready, namedCheck{name: name, check: check})
}

// CachedCheck runs check at most once per ttl and reuses its answer in
// between, so a probe every second does not cost a round trip every second.
// Concurrent callers share one run.
func CachedCheck(ttl time.Duration, check ReadyCheck) ReadyCheck {
	var mu sync.Mutex
	var at time.Time
	var last error
	return func(ctx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if !at.IsZero() && time.Since(at) < ttl {
			return last
		}
		last = check(ctx)
		at = time.Now()
		return last
	}
}

func (s *Server) livez(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// readyz answers {"status":"ok","checks":{"database":"ok",...}} or a 503
// with "degraded" and the checks that failed marked "failing". A check that
// returned ErrDegraded is marked "degraded" and keeps the 200. Why a check
// failed goes to the log (once per change), not to an unauthenticated caller.
func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), readyTimeout)
	defer cancel()

	checks := []namedCheck{{"database", s.store.Ping}}
	if s.verifier != nil {
		checks = append(checks, namedCheck{"signing_keys", func(ctx context.Context) error {
			if err := s.verifier.Ready(ctx); err != nil {
				return fmt.Errorf("%w: %w", ErrDegraded, err)
			}
			return nil
		}})
	}
	checks = append(checks, s.ready...)

	results := make([]error, len(checks))
	var wg sync.WaitGroup
	for i, c := range checks {
		wg.Go(func() { results[i] = c.check(ctx) })
	}
	wg.Wait()

	status, body := http.StatusOK, map[string]string{}
	for i, c := range checks {
		state := "ok"
		switch {
		case errors.Is(results[i], ErrDegraded):
			state = "degraded"
		case results[i] != nil:
			state, status = "failing", http.StatusServiceUnavailable
		}
		body[c.name] = state
		if prev, _ := s.readyState.Swap(c.name, state); prev != state {
			if results[i] != nil {
				s.log.WarnContext(r.Context(), "not ready", "check", c.name, "error", results[i])
			} else if prev != nil {
				s.log.InfoContext(r.Context(), "ready again", "check", c.name)
			}
		}
	}
	overall := "ok"
	if status != http.StatusOK {
		overall = "degraded"
	}
	writeJSON(w, status, map[string]any{"status": overall, "checks": body})
}

// metrics serves Prometheus text. With METRICS_TOKEN set it wants that
// bearer token; without one it is open in development and off otherwise, so
// a deployment never publishes its traffic numbers by accident.
func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	switch {
	case s.metricsToken != "":
		token, ok := auth.BearerToken(r)
		if !ok || subtle.ConstantTimeCompare([]byte(token), []byte(s.metricsToken)) != 1 {
			unauthorized(w, "Metrics need the METRICS_TOKEN bearer token")
			return
		}
	case !s.metricsOpen:
		http.NotFound(w, r)
		return
	}
	obs.MetricsHandler().ServeHTTP(w, r)
}

// WithMetrics sets who may read /metrics: the holder of token, or anyone
// when token is empty and open is true (CONDUIT_DEV=1).
func (s *Server) WithMetrics(token string, open bool) *Server {
	s.metricsToken, s.metricsOpen = token, open
	return s
}
