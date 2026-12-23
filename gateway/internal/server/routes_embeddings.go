package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/embed"
)

// WithEmbeddings installs the embeddings settings (routes below). Without it
// the routes answer 503.
func (s *Server) WithEmbeddings(es *embed.Settings) *Server {
	s.emb = es
	return s
}

// registerEmbeddings mounts a workspace's embeddings settings (ADR-009): the
// space it searches, a switch to another (re-embed progress, cancel) and its
// own provider key. Anyone in the workspace may look; changing it is admin.
func (s *Server) registerEmbeddings(rt *router) {
	rt.handle("GET /v1/settings/embeddings", auth.RoleDemo, s.withTenant(s.getEmbeddings))
	rt.handle("PUT /v1/settings/embeddings", auth.RoleAdmin, s.withTenant(s.putEmbeddings))
	rt.handle("DELETE /v1/settings/embeddings/key", auth.RoleAdmin, s.withTenant(s.deleteEmbeddingsKey))
}

func (s *Server) embeddingsConfigured(w http.ResponseWriter) bool {
	if s.emb == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("Embeddings settings are not configured"))
		return false
	}
	return true
}

func (s *Server) getEmbeddings(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.embeddingsConfigured(w) {
		return
	}
	st, err := s.emb.Get(r.Context(), p.Tenant)
	if err != nil {
		s.internalError(w, "read embeddings settings", err, p)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) putEmbeddings(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.embeddingsConfigured(w) {
		return
	}
	var c embed.Change
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("Body must be JSON: {space, key?, confirm_external?}"))
		return
	}
	st, err := s.emb.Put(r.Context(), p.Tenant, actorOf(p), c)
	var bad embed.ErrInvalid
	if errors.As(err, &bad) {
		writeJSON(w, http.StatusBadRequest, errorBody(bad.Reason))
		return
	}
	if err != nil {
		s.internalError(w, "change embeddings settings", err, p)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) deleteEmbeddingsKey(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.embeddingsConfigured(w) {
		return
	}
	err := s.emb.DeleteKey(r.Context(), p.Tenant, actorOf(p))
	if errors.Is(err, embed.ErrKeyInUse) {
		writeJSON(w, http.StatusConflict, errorBody(err.Error()))
		return
	}
	if err != nil {
		s.internalError(w, "remove the embeddings key", err, p)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
