package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"

	"github.com/samanx10/conduit/gateway/internal/answer"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/ratelimit"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/upload"
)

// RetrievalDeps are the knowledge routes' collaborators beyond the core
// Server: uploads, answers and BYOK keys. Kept in one struct, set once at
// startup, so the governance routes and this file never edit the same lines.
type RetrievalDeps struct {
	Storage        upload.Storage
	Trigger        upload.Trigger
	MaxUploadBytes int64
	Answers        *answer.Service
	Keys           *answer.KeyStore
	// Quota caps each tenant's documents and stored bytes (zero: no cap).
	Quota store.Quota
	// UploadLimiter meters uploads per user (nil: no limit, tests only).
	UploadLimiter ratelimit.Limiter
	UploadLimit   ratelimit.Limit
}

// WithRetrieval installs the knowledge routes' collaborators.
func (s *Server) WithRetrieval(d RetrievalDeps) *Server {
	if d.Trigger == nil {
		d.Trigger = upload.PollingTrigger{}
	}
	if d.MaxUploadBytes <= 0 {
		d.MaxUploadBytes = 20 << 20
	}
	s.rt = d
	return s
}

// registerRetrieval mounts the human-facing knowledge routes: documents and
// upload, search and its debugger, cited answers and the BYOK model key.
// Every chunk read goes through the one tenant + ACL function in
// internal/retrieval, and Scope is built from the verified token only.
func (s *Server) registerRetrieval(rt *router) {
	rt.handle("GET /v1/documents", auth.RoleDemo, s.documents)
	rt.handle("POST /v1/documents", auth.RoleMember, s.uploadDocument)
	rt.handle("DELETE /v1/documents/{id}", auth.RoleAdmin, s.deleteDocument)
	rt.handle("POST /v1/search", auth.RoleDemo, s.search)
	rt.handle("POST /v1/search/debug", auth.RoleDemo, s.searchDebug)
	rt.handle("POST /v1/answer", auth.RoleDemo, s.answer)
	rt.handle("GET /v1/settings/model-key", auth.RoleDemo, s.getModelKey)
	rt.handle("PUT /v1/settings/model-key", auth.RoleAdmin, s.putModelKey)
	rt.handle("DELETE /v1/settings/model-key", auth.RoleAdmin, s.deleteModelKey)
	// Document detail, re-ingest, ACLs, the deletion trace, the sample
	// corpus and the model-key test (routes_documents.go).
	s.registerDocuments(rt)
}

// scopeOf is the only place a retrieval Scope is built. Note what is not here:
// nothing from the request reaches it.
func scopeOf(p auth.Principal) retrieval.Scope {
	return retrieval.Scope{Tenant: p.Tenant, Groups: p.Groups}
}

// documents lists one page of the caller's documents, newest first:
//
//	GET /v1/documents?status=failed&q=policy&limit=50&cursor=<next_cursor>
//
// with the page, the per-status counts for the chips, the workspace's usage
// against its quota and, when uploads are metered, what the caller has left
// this hour.
func (s *Server) documents(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if p.Tenant == "" {
		writeJSON(w, http.StatusOK, map[string]any{"documents": []any{}, "next_cursor": nil, "total": 0})
		return
	}
	q := r.URL.Query()
	query := store.DocumentQuery{Status: q.Get("status"), Title: q.Get("q"), Cursor: q.Get("cursor")}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeJSON(w, http.StatusBadRequest, errorBody("limit must be a positive integer"))
			return
		}
		query.Limit = n
	}
	page, err := s.store.Documents(r.Context(), p.Tenant, p.Groups, query)
	var bad store.ErrBadQuery
	if errors.As(err, &bad) {
		writeJSON(w, http.StatusBadRequest, errorBody(bad.Reason))
		return
	}
	if err != nil {
		s.log.Error("list documents", "error", err, "tenant", p.Tenant)
		writeJSON(w, http.StatusInternalServerError, errorBody("Could not list documents"))
		return
	}
	usage, err := s.store.Usage(r.Context(), p.Tenant, s.rt.Quota)
	if err != nil {
		s.log.Error("document usage", "error", err, "tenant", p.Tenant)
		writeJSON(w, http.StatusInternalServerError, errorBody("Could not list documents"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"documents": page.Documents, "next_cursor": page.NextCursor, "total": page.Total,
		"counts": page.Counts, "usage": usage, "uploads": s.uploadAllowance(r, p),
		"max_upload_bytes": s.rt.MaxUploadBytes,
	})
}

// uploadAllowance is the caller's upload meter for this hour, or nil when
// uploads aren't metered (or the limiter can't say).
func (s *Server) uploadAllowance(r *http.Request, p auth.Principal) map[string]any {
	peeker, ok := s.rt.UploadLimiter.(ratelimit.Peeker)
	if !ok {
		return nil
	}
	res, err := peeker.Peek(r.Context(), uploadKey(p), s.rt.UploadLimit)
	if err != nil {
		s.log.Warn("upload allowance", "error", err)
		return nil
	}
	return map[string]any{"per_hour": s.rt.UploadLimit.PerMinute, "remaining": res.Remaining}
}

// maxGroupsField caps one "groups" form field.
const maxGroupsField = 4 << 10

// uploadDocument accepts one multipart file (field "file"), stores its bytes
// and queues it for ingestion. 202: the document is pending until the worker
// has processed it, and GET /v1/documents shows the job's progress.
//
// Optional "groups" fields (repeated, or comma-separated) limit the document
// to those teams, before or after the file. The uploader must be in one of
// them: nobody can hide a document from themselves.
//
// The bytes are hashed while they stream to storage. If the workspace
// already holds the same bytes the stored copy is removed and the answer is
// 200 with duplicate_of, not a second document.
func (s *Server) uploadDocument(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if p.Tenant == "" {
		writeJSON(w, http.StatusForbidden, errorBody("DENIED"))
		return
	}
	if s.rt.Storage == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("Uploads are not configured"))
		return
	}
	// Before a byte of the body is read: a refused upload costs nothing.
	remaining, ok := s.uploadRateOK(w, r, p)
	if !ok {
		return
	}
	// The limit covers the whole body; the multipart framing is small.
	r.Body = http.MaxBytesReader(w, r.Body, s.rt.MaxUploadBytes+64<<10)
	mr, err := r.MultipartReader()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("Body must be multipart/form-data with a file field"))
		return
	}
	var groups []string
	var part *multipart.Part
	for part == nil {
		next, err := mr.NextPart()
		if err != nil {
			s.uploadReadError(w, err, "Body must contain a file field")
			return
		}
		switch {
		case next.FormName() == "file" && next.FileName() != "":
			part = next
			continue
		case next.FormName() == "groups":
			v, err := readField(next)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, errorBody("groups must be short text fields"))
				return
			}
			groups = append(groups, splitGroups(v)...)
		}
		next.Close()
	}
	defer part.Close()
	if _, err := store.CleanACL(groups); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody(err.Error()))
		return
	}

	head := make([]byte, upload.SniffLen)
	n, err := io.ReadFull(part, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		s.uploadReadError(w, err, "Could not read the file")
		return
	}
	head = head[:n]
	kind, err := upload.Validate(part.FileName(), head)
	if err != nil {
		writeJSON(w, http.StatusUnsupportedMediaType, errorBody(err.Error()))
		return
	}

	// The storage key is ours, not the client's file name: no path tricks,
	// and two uploads of "notes.md" never collide.
	key := fmt.Sprintf("%s/%s%s", safeSegment(p.Tenant), randomID(), kind.Ext)
	hash := sha256.New()
	body := io.MultiReader(bytes.NewReader(head), io.LimitReader(part, s.rt.MaxUploadBytes-int64(n)+1))
	counted := &countingReader{r: io.TeeReader(body, hash)}
	uri, err := s.rt.Storage.Put(r.Context(), key, counted)
	if err != nil {
		s.uploadReadError(w, err, "Could not store the file")
		return
	}
	discard := func() { _ = s.rt.Storage.Delete(context.WithoutCancel(r.Context()), uri) }
	if counted.n > s.rt.MaxUploadBytes {
		discard()
		writeJSON(w, http.StatusRequestEntityTooLarge, errorBody(fmt.Sprintf("Files are limited to %d MB", s.rt.MaxUploadBytes>>20)))
		return
	}
	// Fields after the file (curl -F file=@x -F groups=hr) count too.
	for {
		next, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			discard()
			s.uploadReadError(w, err, "Could not read the form")
			return
		}
		if next.FormName() == "groups" {
			v, err := readField(next)
			if err != nil {
				discard()
				writeJSON(w, http.StatusBadRequest, errorBody("groups must be short text fields"))
				return
			}
			groups = append(groups, splitGroups(v)...)
		}
		next.Close()
	}
	acl, err := store.CleanACL(groups)
	if err == nil {
		err = store.CheckReachable(acl, p.Groups)
	}
	if err != nil {
		discard()
		writeJSON(w, http.StatusBadRequest, errorBody(err.Error()))
		return
	}

	queued, err := s.store.EnqueueDocument(r.Context(), store.Upload{
		Tenant: p.Tenant, Title: upload.Title(part.FileName()), SourceURI: uri, Mime: kind.Mime,
		Size: counted.n, SHA256: hex.EncodeToString(hash.Sum(nil)), CreatedBy: p.Subject, ACL: acl,
	}, s.rt.Quota)
	var dup store.ErrDuplicate
	if errors.As(err, &dup) {
		discard()
		body := map[string]any{"duplicate": true, "duplicate_of": nil, "uploads_remaining": remaining,
			"detail": "This file is already in the workspace, in a document you can't open."}
		if dup.VisibleTo(p.Groups) {
			body["duplicate_of"] = dup
			body["detail"] = "Already uploaded as " + dup.Title + "."
		}
		writeJSON(w, http.StatusOK, body)
		return
	}
	var over store.ErrQuota
	if errors.As(err, &over) {
		// 409, not 413 or 429: the file is within the per-file limit and
		// waiting won't help; the workspace is full until something is deleted.
		discard()
		writeJSON(w, http.StatusConflict, errorBody(over.Reason))
		return
	}
	if err != nil {
		discard()
		s.log.Error("enqueue upload", "error", err, "tenant", p.Tenant)
		writeJSON(w, http.StatusInternalServerError, errorBody("Could not queue the document"))
		return
	}
	if err := s.rt.Trigger.Trigger(r.Context(), queued.JobID); err != nil {
		// The job is committed; a poller or the next trigger still picks it up.
		s.log.Warn("ingest trigger failed", "error", err, "job", queued.JobID)
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"document_id": queued.DocumentID, "job_id": queued.JobID, "title": queued.Title,
		"status": queued.Status, "job_status": queued.JobStatus, "acl": acl,
		"duplicate": false, "uploads_remaining": remaining,
	})
}

// readField reads one small text form field.
func readField(p *multipart.Part) (string, error) {
	b, err := io.ReadAll(io.LimitReader(p, maxGroupsField+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxGroupsField {
		return "", errors.New("field too long")
	}
	return string(b), nil
}

// splitGroups accepts "hr", "hr,it" and "hr, it".
func splitGroups(v string) []string {
	var out []string
	for _, g := range strings.Split(v, ",") {
		if g = strings.TrimSpace(g); g != "" {
			out = append(out, g)
		}
	}
	return out
}

func (s *Server) uploadReadError(w http.ResponseWriter, err error, fallback string) {
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		writeJSON(w, http.StatusRequestEntityTooLarge, errorBody(fmt.Sprintf("Files are limited to %d MB", s.rt.MaxUploadBytes>>20)))
		return
	}
	if errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, errorBody(fallback))
		return
	}
	s.log.Error("upload", "error", err)
	writeJSON(w, http.StatusBadRequest, errorBody(fallback))
}

func randomID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func safeSegment(v string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, v)
}

type searchRequest struct {
	Query string `json:"query"`
	Limit int    `json:"limit"`
	Mode  string `json:"mode"`
}

func decodeQuery(w http.ResponseWriter, r *http.Request) (searchRequest, retrieval.Mode, bool) {
	var req searchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("Body must be JSON"))
		return req, "", false
	}
	req.Query = strings.TrimSpace(req.Query)
	if req.Query == "" {
		writeJSON(w, http.StatusBadRequest, errorBody("query is required"))
		return req, "", false
	}
	if len(req.Query) > 2000 {
		writeJSON(w, http.StatusBadRequest, errorBody("query is limited to 2000 characters"))
		return req, "", false
	}
	mode, err := retrieval.ParseMode(req.Mode)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody(err.Error()))
		return req, "", false
	}
	return req, mode, true
}

func (s *Server) retrievalError(w http.ResponseWriter, err error, p auth.Principal, what string) {
	if errors.Is(err, retrieval.ErrNoTenant) {
		writeJSON(w, http.StatusForbidden, errorBody("DENIED"))
		return
	}
	s.log.Error(what, "error", err, "tenant", p.Tenant)
	writeJSON(w, http.StatusInternalServerError, errorBody("Search failed"))
}

func (s *Server) search(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	req, mode, ok := decodeQuery(w, r)
	if !ok {
		return
	}
	res, err := s.repo.SearchInfo(r.Context(), scopeOf(p), retrieval.Query{Text: req.Query, Limit: req.Limit, Mode: mode})
	if err != nil {
		s.retrievalError(w, err, p, "search")
		return
	}
	hits := res.Hits
	if hits == nil {
		hits = []retrieval.Hit{}
	}
	// degraded: the query could not be embedded, so these are keyword hits.
	writeJSON(w, http.StatusOK, map[string]any{"mode": mode, "hits": hits, "space": res.Space, "degraded": res.Degraded})
}

func (s *Server) searchDebug(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	req, _, ok := decodeQuery(w, r)
	if !ok {
		return
	}
	dbg, err := s.repo.Debug(r.Context(), scopeOf(p), retrieval.Query{Text: req.Query, Limit: req.Limit})
	if err != nil {
		s.retrievalError(w, err, p, "search debug")
		return
	}
	writeJSON(w, http.StatusOK, dbg)
}

type answerRequest struct {
	Question string `json:"question"`
}

func (s *Server) answer(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if s.rt.Answers == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("Answers are not configured"))
		return
	}
	var req answerRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("Body must be JSON"))
		return
	}
	req.Question = strings.TrimSpace(req.Question)
	if req.Question == "" || len(req.Question) > 2000 {
		writeJSON(w, http.StatusBadRequest, errorBody("question is required (at most 2000 characters)"))
		return
	}
	res, err := s.rt.Answers.Answer(r.Context(), scopeOf(p), req.Question)
	if err != nil {
		if errors.Is(err, answer.ErrModel) {
			s.log.Warn("answer model", "error", err, "tenant", p.Tenant)
			writeJSON(w, http.StatusBadGateway, errorBody("The answer model failed: "+providerReason(err)))
			return
		}
		s.retrievalError(w, err, p, "answer")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// providerReason keeps only the last segment of a model error ("provider
// returned 401"), which never contains the key or the prompt.
func providerReason(err error) string {
	msg := err.Error()
	if i := strings.LastIndex(msg, ": "); i >= 0 {
		return msg[i+2:]
	}
	return msg
}

func (s *Server) getModelKey(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if p.Tenant == "" {
		writeJSON(w, http.StatusForbidden, errorBody("DENIED"))
		return
	}
	if s.rt.Keys == nil {
		writeJSON(w, http.StatusOK, answer.KeyInfo{})
		return
	}
	info, err := s.rt.Keys.Get(r.Context(), p.Tenant)
	if err != nil {
		s.log.Error("get model key", "error", err, "tenant", p.Tenant)
		writeJSON(w, http.StatusInternalServerError, errorBody("Could not read the model key"))
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) putModelKey(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if p.Tenant == "" {
		writeJSON(w, http.StatusForbidden, errorBody("DENIED"))
		return
	}
	if s.rt.Keys == nil || !s.rt.Keys.Enabled() {
		writeJSON(w, http.StatusServiceUnavailable, errorBody(answer.ErrDisabled.Error()))
		return
	}
	var in answer.KeyInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("Body must be JSON"))
		return
	}
	info, err := s.rt.Keys.Put(r.Context(), p.Tenant, actorOf(p), in)
	if err != nil {
		var bad answer.ErrInvalidKey
		if errors.As(err, &bad) {
			writeJSON(w, http.StatusBadRequest, errorBody(bad.Reason))
			return
		}
		s.log.Error("put model key", "error", err, "tenant", p.Tenant)
		writeJSON(w, http.StatusInternalServerError, errorBody("Could not store the model key"))
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) deleteModelKey(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if p.Tenant == "" {
		writeJSON(w, http.StatusForbidden, errorBody("DENIED"))
		return
	}
	if s.rt.Keys != nil {
		if err := s.rt.Keys.Delete(r.Context(), p.Tenant, actorOf(p)); err != nil {
			s.log.Error("delete model key", "error", err, "tenant", p.Tenant)
			writeJSON(w, http.StatusInternalServerError, errorBody("Could not clear the model key"))
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
