package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
)

// registerRetrieval mounts the human-facing knowledge routes: documents,
// search and (later) upload, the search debugger and cited answers. Every
// read goes through the one tenant + ACL function in internal/retrieval.
func (s *Server) registerRetrieval(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/documents", s.requireHuman(s.documents))
	mux.HandleFunc("POST /v1/search", s.requireHuman(s.search))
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
