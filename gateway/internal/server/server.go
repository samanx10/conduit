// Package server wires the gateway's HTTP surface.
//
// Probes (/livez, /readyz, /healthz), /metrics, /me, the admin API for the
// web app and API keys, and the MCP endpoint with its eight-stage pipeline.
// The admin API's stages 1 and 2 (authenticate, tenant scope) are the
// pipeline's shape: verify the token, take the tenant from it, never from args.
package server

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/embed"
	"github.com/samanx10/conduit/gateway/internal/obs"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/upstream"
)

type Server struct {
	store       *store.Store
	verifier    *auth.HumanVerifier
	repo        *retrieval.Repository
	log         *slog.Logger
	corsOrigins map[string]bool
	rt          RetrievalDeps // routes_retrieval.go
	gov         *Governance   // set by SetGovernance (routes_governance.go)
	// hashSlots caps concurrent /oauth/token secret checks (set by SetGovernance).
	hashSlots chan struct{}
	// routes is what Handler registered, with each route's least role (roles.go).
	routes []RouteRule
	// apiKeys verifies admin API keys (cdk_) on /v1; nil without a store.
	apiKeys *auth.APIKeyVerifier
	ws      WorkspaceDeps // routes_workspace.go
	closed  closedCache   // which workspaces their owner deleted
	// Probes and metrics (health.go).
	ready        []namedCheck
	readyState   sync.Map // check name -> last state, to log changes only
	metricsToken string
	metricsOpen  bool
	ov           *Oversight        // set by SetOversight (routes_oversight.go)
	emb          *embed.Settings   // routes_embeddings.go
	upstreams    *upstream.Service // set by SetGovernance (routes_upstreams.go)
}

func New(st *store.Store, verifier *auth.HumanVerifier, repo *retrieval.Repository, log *slog.Logger, origins []string) *Server {
	allowed := make(map[string]bool, len(origins))
	for _, o := range origins {
		allowed[o] = true
	}
	s := &Server{store: st, verifier: verifier, repo: repo, log: log, corsOrigins: allowed}
	if st != nil {
		s.apiKeys = auth.NewAPIKeyVerifier(st)
	}
	return s
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	rt := &router{s: s, mux: mux}
	rt.public("GET /livez", s.livez)
	rt.public("GET /readyz", s.readyz)
	rt.public("GET /healthz", s.readyz)
	rt.public("GET /metrics", s.metrics)
	rt.handle("GET /me", auth.RoleDemo, s.me)
	// Route groups live in their own files so separate work streams don't
	// collide in this one: retrieval (documents, search, answers) and
	// governance (MCP, agents, grants, approvals, audit). Each takes the
	// router, which records every route's least role (roles.go).
	s.registerRetrieval(rt)
	s.registerGovernance(rt)
	s.registerWorkspace(rt)
	s.registerOversight(rt)
	s.registerEmbeddings(rt)
	s.registerConfig(rt)
	s.registerUpstreams(rt)
	s.registerUpstreamOAuth(rt)
	s.registerCLI(rt)
	s.registerSlack(rt)
	s.registerRunner(rt)
	s.routes = rt.rules
	// Outside in: CORS answers preflights, every request gets an id, the
	// request line is logged (with what handlers learned about it), and a
	// panic becomes a 500 that the log line above still records.
	return s.withCORS(obs.RequestID(s.withLogging(obs.Recover(s.log, mux))))
}

type principalKey struct{}

// KeysUnavailableDetail is the 503 a person's request gets while the web
// app's signing keys are not loaded. API keys and agents are not affected.
const KeysUnavailableDetail = "The gateway can't check sign-ins yet: it hasn't loaded the web app's signing keys. Try again in a minute."

// requireHuman is pipeline stages 1 and 2 for the admin API: verify the
// credential, then hand the handler a principal whose tenant it must use
// as-is. A credential is a person's session token from the web app or a
// workspace's admin API key (cdk_, contract K1); agent tokens never pass.
func (s *Server) requireHuman(next func(http.ResponseWriter, *http.Request, auth.Principal)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := auth.BearerToken(r)
		if !ok {
			unauthorized(w, "Missing bearer token")
			return
		}
		if auth.LooksLikeAPIKey(token) {
			s.withAPIKey(w, r, token, next)
			return
		}
		principal, err := s.verifier.Verify(r.Context(), token)
		if err != nil {
			if errors.Is(err, auth.ErrKeysUnavailable) {
				// The web app's keys haven't loaded (it is down, or the
				// gateway started before it): nothing unverified passes.
				s.log.ErrorContext(r.Context(), "jwks unavailable", "error", err)
				w.Header().Set("Retry-After", "30")
				writeJSON(w, http.StatusServiceUnavailable, errorBody(KeysUnavailableDetail))
				return
			}
			unauthorized(w, "Invalid token")
			return
		}
		annotate(r, principal)
		next(w, r, principal)
	}
}

func (s *Server) withAPIKey(w http.ResponseWriter, r *http.Request, token string, next func(http.ResponseWriter, *http.Request, auth.Principal)) {
	if s.apiKeys == nil {
		unauthorized(w, "Invalid token")
		return
	}
	principal, err := s.apiKeys.Verify(r.Context(), token)
	if errors.Is(err, auth.ErrInvalidToken) {
		unauthorized(w, "Invalid API key")
		return
	}
	if err != nil {
		s.log.ErrorContext(r.Context(), "api key lookup", "error", err)
		writeJSON(w, http.StatusServiceUnavailable, errorBody("Could not check the API key"))
		return
	}
	annotate(r, principal)
	next(w, r, principal)
}

// annotate puts who is calling on every later log line of the request: the
// workspace, the user id or API key id, never a name or an email.
func annotate(r *http.Request, p auth.Principal) {
	obs.Annotate(r.Context(), slog.String("tenant", p.Tenant), slog.String("kind", string(p.Kind)),
		slog.String("sub", p.Subject), slog.String("key_id", p.KeyID))
}

func (s *Server) me(w http.ResponseWriter, _ *http.Request, p auth.Principal) {
	// The claim is called "tenant" here because that is what Conduit calls a
	// workspace; the web app mints it under the same name (lib/product.ts).
	groups := p.Groups
	if groups == nil {
		groups = []string{}
	}
	body := map[string]any{
		"sub": p.Subject, "role": p.Role, "tenant": nilIfEmpty(p.Tenant),
		"groups": groups, "name": nilIfEmpty(p.Name), "email": nilIfEmpty(p.Email),
		"kind": p.Kind,
	}
	writeJSON(w, http.StatusOK, body)
}

// withLogging writes one line per request, with the request id and what the
// handlers noted (tenant, agent, trace), and feeds the HTTP metrics. Probes
// and scrapes log at debug: one a second would drown everything else.
func (s *Server) withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		took := time.Since(start)
		// The mux sets the matched pattern on r; "" means nothing matched.
		route := r.Pattern
		if route == "" {
			route = "unmatched"
		}
		obs.HTTPRequests.Inc(route, strconv.Itoa(rec.status))
		obs.HTTPSeconds.Observe(took.Seconds(), route)
		level := slog.LevelInfo
		switch r.URL.Path {
		case "/livez", "/readyz", "/healthz", "/metrics":
			level = slog.LevelDebug
		}
		if rec.status >= 500 {
			level = slog.LevelError
		}
		s.log.LogAttrs(r.Context(), level, "request",
			slog.String("method", r.Method), slog.String("path", requestPathForLog(r, route)), slog.String("route", route),
			slog.Int("status", rec.status), slog.Int64("ms", took.Milliseconds()))
	})
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" && s.corsOrigins[origin] {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Request-Id")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Expose-Headers", "X-Request-Id")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the connection (per-route deadlines).
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Flush passes a streamed response on (the MCP SDK flushes event streams).
func (r *statusRecorder) Flush() { _ = http.NewResponseController(r.ResponseWriter).Flush() }

// writeJSON encodes before writing the status: encoding after WriteHeader sent
// a 200 with an empty body when a value could not be encoded (a NaN score).
func writeJSON(w http.ResponseWriter, status int, body any) {
	b, err := json.Marshal(body)
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		slog.Error("encode response", "error", err, "status", status)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"detail":"Could not encode the response"}` + "\n"))
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
}

// The web app reads `detail` for the human-readable reason (lib/api.ts).
func errorBody(detail string) map[string]string { return map[string]string{"detail": detail} }

func unauthorized(w http.ResponseWriter, detail string) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeJSON(w, http.StatusUnauthorized, errorBody(detail))
}

func nilIfEmpty(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func requestPathForLog(r *http.Request, route string) string {
	if r.PathValue("code") != "" {
		return route
	}
	return r.URL.Path
}
