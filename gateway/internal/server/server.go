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
	"strconv"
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
	mux.HandleFunc("GET /v1/documents", s.requireHuman(s.documents))
	mux.HandleFunc("POST /v1/search", s.requireHuman(s.search))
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

func (s *Server) me(w http.ResponseWriter, _ *http.Request, p auth.Principal) {
	// The claim is called "tenant" here because that is what Conduit calls a
	// workspace; the web app mints it under the same name (lib/product.ts).
	body := map[string]any{"sub": p.Subject, "role": p.Role, "tenant": nilIfEmpty(p.Tenant)}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) documents(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if p.Tenant == "" {
		writeJSON(w, http.StatusOK, map[string]any{"documents": []any{}})
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	docs, err := s.store.Documents(r.Context(), p.Tenant, limit)
	if err != nil {
		s.log.Error("list documents", "error", err, "tenant", p.Tenant)
		writeJSON(w, http.StatusInternalServerError, errorBody("Could not list documents"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"documents": docs})
}

type searchRequest struct {
	Query string `json:"query"`
	Limit int    `json:"limit"`
}

func (s *Server) search(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var req searchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("Body must be JSON"))
		return
	}
	if req.Query == "" {
		writeJSON(w, http.StatusBadRequest, errorBody("query is required"))
		return
	}

	hits, err := s.repo.Search(r.Context(),
		// Note what is not here: nothing from the request body reaches Scope.
		retrieval.Scope{Tenant: p.Tenant},
		retrieval.Query{Text: req.Query, Limit: req.Limit, Mode: retrieval.ModeVector})
	if err != nil {
		if errors.Is(err, retrieval.ErrNoTenant) {
			writeJSON(w, http.StatusForbidden, errorBody("DENIED"))
			return
		}
		s.log.Error("search", "error", err, "tenant", p.Tenant)
		writeJSON(w, http.StatusInternalServerError, errorBody("Search failed"))
		return
	}
	if hits == nil {
		hits = []retrieval.Hit{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"mode": retrieval.ModeVector, "hits": hits})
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
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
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

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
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
