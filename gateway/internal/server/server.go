// Package server wires the gateway's HTTP surface.
//
// Today: /healthz, /me and a read-only admin API for the web app. The MCP
// endpoint and the eight-stage pipeline mount on the same mux later; the
// pipeline's stages 1 and 2 (authenticate, tenant scope) are already the
// shape used here: verify the token, take the tenant from it, never from args.
package server

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/store"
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
}

func New(st *store.Store, verifier *auth.HumanVerifier, repo *retrieval.Repository, log *slog.Logger, origins []string) *Server {
	allowed := make(map[string]bool, len(origins))
	for _, o := range origins {
		allowed[o] = true
	}
	return &Server{store: st, verifier: verifier, repo: repo, log: log, corsOrigins: allowed}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /me", s.requireHuman(s.me))
	// Route groups live in their own files so separate work streams don't
	// collide in this one: retrieval (documents, search, answers) and
	// governance (MCP, agents, grants, approvals, audit).
	s.registerRetrieval(mux)
	s.registerGovernance(mux)
	return s.withCORS(s.withLogging(mux))
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ping(r.Context()); err != nil {
		// Readiness, not liveness: a gateway that can't reach Postgres can't
		// serve a single tool call, so it should leave the load balancer.
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "degraded", "error": "database unreachable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type principalKey struct{}

// requireHuman is pipeline stages 1 and 2 for the admin API: verify the token,
// then hand the handler a principal whose tenant it must use as-is.
func (s *Server) requireHuman(next func(http.ResponseWriter, *http.Request, auth.Principal)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := auth.BearerToken(r)
		if !ok {
			unauthorized(w, "Missing bearer token")
			return
		}
		principal, err := s.verifier.Verify(r.Context(), token)
		if err != nil {
			if errors.Is(err, auth.ErrKeysUnavailable) {
				s.log.Error("jwks unavailable", "error", err)
				writeJSON(w, http.StatusServiceUnavailable, errorBody("Key set unavailable"))
				return
			}
			unauthorized(w, "Invalid token")
			return
		}
		next(w, r, principal)
	}
}

// demoReadOnly is what a demo sign-in gets on any change. Every visitor shares
// the demo workspace, so one of them must not be able to revoke its agents,
// decide its held calls or swap its model key for everyone else.
const demoReadOnly = "The demo workspace is read-only. Sign up to make changes."

// requireMember refuses demo sign-ins on mutating routes. Reads, search, the
// retrieval debugger and answers stay open: they are the demo.
func (s *Server) requireMember(next func(http.ResponseWriter, *http.Request, auth.Principal)) func(http.ResponseWriter, *http.Request, auth.Principal) {
	return func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		if p.Role == "demo" {
			writeJSON(w, http.StatusForbidden, errorBody(demoReadOnly))
			return
		}
		next(w, r, p)
	}
}

func (s *Server) me(w http.ResponseWriter, _ *http.Request, p auth.Principal) {
	// The claim is called "tenant" here because that is what Conduit calls a
	// workspace; the web app mints it under the same name (lib/product.ts).
	body := map[string]any{"sub": p.Subject, "role": p.Role, "tenant": nilIfEmpty(p.Tenant)}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.log.Info("request",
			"method", r.Method, "path", r.URL.Path,
			"status", rec.status, "ms", time.Since(start).Milliseconds())
	})
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" && s.corsOrigins[origin] {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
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
