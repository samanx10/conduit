package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/samanx10/conduit/gateway/internal/answer"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/store"
)

// Documents beyond list, upload and delete (Phase 8 W4): one document with
// its ingest history and passages, re-ingest, the "Visible to" ACL, the
// deletion trace, loading the sample corpus, and testing the model key.
// Registered from registerRetrieval, so server.go needs no edit.
func (s *Server) registerDocuments(rt *router) {
	rt.handle("GET /v1/documents/deletions", auth.RoleDemo, s.documentDeletions)
	rt.handle("GET /v1/documents/{id}", auth.RoleDemo, s.document)
	rt.handle("GET /v1/documents/{id}/passages", auth.RoleDemo, s.documentPassages)
	rt.handle("POST /v1/documents/{id}/reingest", auth.RoleMember, s.reingestDocument)
	rt.handle("PATCH /v1/documents/{id}/acl", auth.RoleAdmin, s.setDocumentACL)
	rt.handle("GET /v1/workspace/sample", auth.RoleDemo, s.sampleStatus)
	rt.handle("POST /v1/workspace/sample", auth.RoleMember, s.loadSample)
	rt.handle("POST /v1/settings/model-key/test", auth.RoleAdmin, s.testModelKey)
}

func (s *Server) noTenant(w http.ResponseWriter, p auth.Principal) bool {
	if p.Tenant == "" {
		writeJSON(w, http.StatusForbidden, errorBody("DENIED"))
		return true
	}
	return false
}

// trigger nudges the ingest worker. The job is committed either way, so a
// failed trigger only means the worker's poll picks it up instead.
func (s *Server) trigger(r *http.Request, jobID int64) {
	if s.rt.Trigger == nil {
		return
	}
	if err := s.rt.Trigger.Trigger(r.Context(), jobID); err != nil {
		s.log.Warn("ingest trigger failed", "error", err, "job", jobID)
	}
}

func (s *Server) documentNotFound(w http.ResponseWriter) {
	writeJSON(w, http.StatusNotFound, errorBody("Document not found"))
}

// document is one document the caller can see, with its quality report and
// its last ingest jobs. Another tenant's id and a restricted one are 404s
// that read exactly like an id that never existed.
func (s *Server) document(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if s.noTenant(w, p) {
		return
	}
	doc, err := s.store.Document(r.Context(), p.Tenant, p.Groups, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		s.documentNotFound(w)
		return
	}
	if err != nil {
		s.log.Error("read document", "error", err, "tenant", p.Tenant)
		writeJSON(w, http.StatusInternalServerError, errorBody("Could not read the document"))
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

// documentPassages pages through one document's chunks in order, with their
// section paths:
//
//	GET /v1/documents/{id}/passages?after=c_123&limit=100
//
// It reads through internal/retrieval's tenant + ACL filter like search does.
func (s *Server) documentPassages(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if s.noTenant(w, p) {
		return
	}
	id := r.PathValue("id")
	// The document check first: a 404 for an id the caller can't see, not
	// an empty list that would confirm nothing and differ from GET {id}.
	if _, err := s.store.Document(r.Context(), p.Tenant, p.Groups, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.documentNotFound(w)
			return
		}
		s.log.Error("read document", "error", err, "tenant", p.Tenant)
		writeJSON(w, http.StatusInternalServerError, errorBody("Could not read the passages"))
		return
	}
	q := r.URL.Query()
	var after int64
	if v := q.Get("after"); v != "" {
		n, err := retrieval.ParseChunkID(v)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errorBody("after must be a chunk id like c_123"))
			return
		}
		after = n
	}
	limit := 100
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > retrieval.MaxDocumentPassages {
			writeJSON(w, http.StatusBadRequest, errorBody("limit must be 1 to "+strconv.Itoa(retrieval.MaxDocumentPassages)))
			return
		}
		limit = n
	}
	hits, err := s.repo.DocumentPassages(r.Context(), scopeOf(p), id, after, limit+1)
	if err != nil {
		s.retrievalError(w, err, p, "document passages")
		return
	}
	var next *string
	if len(hits) > limit {
		hits = hits[:limit]
		last := hits[limit-1].ChunkID
		next = &last
	}
	if hits == nil {
		hits = []retrieval.Hit{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"passages": hits, "next_cursor": next})
}

// reingestDocument queues a fresh ingest job for one document (Retry on a
// failed one, Re-ingest on any): 202 with the new job, 409 while one is
// already queued or running.
func (s *Server) reingestDocument(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if s.noTenant(w, p) {
		return
	}
	queued, err := s.store.Reingest(r.Context(), p.Tenant, p.Groups, r.PathValue("id"), actorOf(p))
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.documentNotFound(w)
		return
	case errors.Is(err, store.ErrJobOpen):
		writeJSON(w, http.StatusConflict, errorBody("This document is already queued for ingestion."))
		return
	case err != nil:
		s.log.Error("reingest document", "error", err, "tenant", p.Tenant)
		writeJSON(w, http.StatusInternalServerError, errorBody("Could not queue the document"))
		return
	}
	s.trigger(r, queued.JobID)
	writeJSON(w, http.StatusAccepted, queued)
}

type aclRequest struct {
	// Groups is the new allow-list; empty means everyone in the workspace.
	Groups *[]string `json:"groups"`
}

// setDocumentACL replaces who can see one document: the document and every
// chunk change in one transaction with a document.acl admin event, so
// search, answers and agents follow it at once.
func (s *Server) setDocumentACL(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if s.noTenant(w, p) {
		return
	}
	var req aclRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("Body must be JSON: {\"groups\": [\"team-slug\", ...]}"))
		return
	}
	if req.Groups == nil {
		writeJSON(w, http.StatusBadRequest, errorBody("groups is required ([] for everyone in the workspace)"))
		return
	}
	doc, err := s.store.SetDocumentACL(r.Context(), p.Tenant, p.Groups, r.PathValue("id"), *req.Groups, actorOf(p))
	var bad store.ErrBadQuery
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.documentNotFound(w)
		return
	case errors.As(err, &bad):
		writeJSON(w, http.StatusBadRequest, errorBody(bad.Reason))
		return
	case errors.Is(err, store.ErrSelfLockout):
		writeJSON(w, http.StatusBadRequest, errorBody("You would lose access to this document: include a team you're in, or keep it visible to everyone."))
		return
	case err != nil:
		s.log.Error("set document acl", "error", err, "tenant", p.Tenant)
		writeJSON(w, http.StatusInternalServerError, errorBody("Could not change who can see the document"))
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

// documentDeletions reads the deletion trace, newest first:
//
//	GET /v1/documents/deletions?before=<next_cursor>&limit=50
func (s *Server) documentDeletions(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if p.Tenant == "" {
		writeJSON(w, http.StatusOK, map[string]any{"deletions": []any{}, "next_cursor": nil})
		return
	}
	q := r.URL.Query()
	var before int64
	limit := 0
	if v := q.Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			writeJSON(w, http.StatusBadRequest, errorBody("before must be a next_cursor from this API"))
			return
		}
		before = n
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeJSON(w, http.StatusBadRequest, errorBody("limit must be a positive integer"))
			return
		}
		limit = n
	}
	page, err := s.store.Deletions(r.Context(), p.Tenant, p.Groups, before, limit)
	var bad store.ErrBadQuery
	if errors.As(err, &bad) {
		writeJSON(w, http.StatusBadRequest, errorBody(bad.Reason))
		return
	}
	if err != nil {
		s.log.Error("list deletions", "error", err, "tenant", p.Tenant)
		writeJSON(w, http.StatusInternalServerError, errorBody("Could not read the deletion history"))
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) sampleStatus(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if s.noTenant(w, p) {
		return
	}
	load, err := s.store.SampleStatus(r.Context(), p.Tenant, p.Groups)
	if err != nil {
		s.log.Error("sample status", "error", err, "tenant", p.Tenant)
		writeJSON(w, http.StatusInternalServerError, errorBody("Could not read the sample load"))
		return
	}
	writeJSON(w, http.StatusOK, load)
}

type sampleRequest struct {
	// Teams are the workspace's team slugs. Sample documents the corpus
	// restricts to a team keep the restriction only if the workspace has that
	// team; otherwise everyone in the workspace can read them. Absent: the
	// caller's own groups are the teams known to exist.
	Teams *[]string `json:"teams"` // at most store.MaxWorkspaceTeams
}

// loadSample queues the sample corpus for the caller's workspace, once: 202
// when this request queued it, 200 with the existing load otherwise (queued,
// running or done). After a failed load it queues a new one.
func (s *Server) loadSample(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if s.noTenant(w, p) {
		return
	}
	var req sampleRequest
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, errorBody("Body must be JSON: {\"teams\": [\"team-slug\", ...]} or empty"))
			return
		}
	}
	teams := p.Groups
	if req.Teams != nil {
		teams = *req.Teams
	}
	teams, err := store.CleanTeams(teams)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	load, created, err := s.store.RequestSample(r.Context(), p.Tenant, p.Groups, teams, actorOf(p))
	if err != nil {
		s.log.Error("load sample", "error", err, "tenant", p.Tenant)
		writeJSON(w, http.StatusInternalServerError, errorBody("Could not queue the sample documents"))
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
		if load.JobID != nil {
			s.trigger(r, *load.JobID)
		}
		s.log.Info("sample load queued", "tenant", p.Tenant, "actor", p.Subject)
	}
	writeJSON(w, status, load)
}

// testModelKey makes one tiny answer call with the stored key and reports
// ok, latency and the provider's reason when it failed. 200 either way: a
// failed test is a result. 404 when no key is stored.
func (s *Server) testModelKey(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if s.noTenant(w, p) {
		return
	}
	if s.rt.Keys == nil || !s.rt.Keys.Enabled() {
		writeJSON(w, http.StatusServiceUnavailable, errorBody(answer.ErrDisabled.Error()))
		return
	}
	res, err := s.rt.Keys.Test(r.Context(), p.Tenant)
	switch {
	case errors.Is(err, answer.ErrNoKey):
		writeJSON(w, http.StatusNotFound, errorBody("No provider key is stored. Save one first."))
		return
	case err != nil:
		s.log.Error("test model key", "error", err, "tenant", p.Tenant)
		writeJSON(w, http.StatusInternalServerError, errorBody("Could not test the model key"))
		return
	}
	s.log.Info("model key tested", "tenant", p.Tenant, "provider", res.Provider, "ok", res.OK, "ms", res.LatencyMS)
	writeJSON(w, http.StatusOK, res)
}
