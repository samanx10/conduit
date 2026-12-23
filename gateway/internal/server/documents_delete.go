package server

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/upload"
)

// Document deletion and the upload rate limit (audit CD-015, CD-016). The
// routes are registered in routes_retrieval.go.

// deleteDocument removes one document of the caller's tenant: its chunks and
// embeddings and ingest jobs with it, in one transaction that also records who
// deleted it. 404 for an id that is not the caller's to see, whether it exists
// in another tenant or not at all. The stored bytes are removed after the
// commit; if that fails the outbox row stays and the sweeper retries, and the
// document stays deleted either way.
func (s *Server) deleteDocument(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if p.Tenant == "" {
		writeJSON(w, http.StatusForbidden, errorBody("DENIED"))
		return
	}
	del, err := s.store.DeleteDocument(r.Context(), p.Tenant, p.Groups, r.PathValue("id"), actorOf(p))
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, errorBody("Document not found"))
		return
	}
	if err != nil {
		s.log.Error("delete document", "error", err, "tenant", p.Tenant)
		writeJSON(w, http.StatusInternalServerError, errorBody("Could not delete the document"))
		return
	}
	s.log.Info("document deleted", "tenant", p.Tenant, "document", del.ID, "chunks", del.Chunks, "actor", p.Subject)
	// The client leaving must not cancel the object delete: the database
	// already says the document is gone.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
	defer cancel()
	s.removeObject(ctx, store.StorageDeletion{ID: del.StorageDeletion, SourceURI: del.SourceURI})
	w.WriteHeader(http.StatusNoContent)
}

// removeObject deletes one stored object and settles its outbox row. A URI the
// storage did not write (a seeded corpus file) has nothing of ours to delete.
func (s *Server) removeObject(ctx context.Context, d store.StorageDeletion) {
	if s.rt.Storage == nil {
		// No storage configured: the row waits for a gateway that has one.
		return
	}
	err := s.rt.Storage.Delete(ctx, d.SourceURI)
	if errors.Is(err, upload.ErrForeignURI) {
		s.log.Info("stored object not written by this storage; nothing to delete", "uri", d.SourceURI)
		err = nil
	}
	if err == nil {
		if err := s.store.FinishStorageDeletion(ctx, d.ID); err != nil {
			s.log.Warn("storage deletion done but its row was not cleared; it will be retried", "error", err, "id", d.ID)
		}
		return
	}
	s.log.Warn("stored object not deleted; will retry", "error", err, "id", d.ID)
	if err := s.store.RetryStorageDeletion(ctx, d.ID, err.Error()); err != nil {
		s.log.Error("record storage deletion retry", "error", err, "id", d.ID)
	}
}

// SweepStorageDeletions retries stored objects whose delete failed (storage
// down, or the gateway stopped between the commit and the delete), every
// interval until ctx ends. Safe to run on every gateway instance.
func (s *Server) SweepStorageDeletions(ctx context.Context, interval time.Duration) {
	if s.rt.Storage == nil {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		s.sweepStorageDeletions(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// sweepStorageDeletions runs one pass and returns how many rows it took.
func (s *Server) sweepStorageDeletions(ctx context.Context) int {
	due, err := s.store.DueStorageDeletions(ctx, 50)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("storage deletion sweep", "error", err)
		}
		return 0
	}
	for _, d := range due {
		objCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		s.removeObject(objCtx, d)
		cancel()
	}
	return len(due)
}

// uploadKey is the upload meter's key: per user, per workspace.
func uploadKey(p auth.Principal) string { return "upload:" + p.Tenant + ":" + p.Subject }

// uploadRateOK meters uploads per user (tenant + subject). Like the token
// endpoint's limiter, a limiter error fails closed. remaining is what the
// caller has left this hour after this upload, or nil when unmetered.
func (s *Server) uploadRateOK(w http.ResponseWriter, r *http.Request, p auth.Principal) (remaining *int, ok bool) {
	if s.rt.UploadLimiter == nil {
		return nil, true
	}
	res, err := s.rt.UploadLimiter.Allow(r.Context(), uploadKey(p), s.rt.UploadLimit)
	if err != nil {
		s.log.Error("upload rate limiter", "error", err)
		writeJSON(w, http.StatusServiceUnavailable, errorBody("Uploads are briefly unavailable. Try again shortly."))
		return nil, false
	}
	if !res.Allowed {
		secs := max(1, int(math.Ceil(res.RetryAfter.Seconds())))
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"detail":      fmt.Sprintf("You've used this hour's %d uploads. Try again in %s.", s.rt.UploadLimit.PerMinute, waitText(secs)),
			"retry_after": secs,
		})
		return nil, false
	}
	return &res.Remaining, true
}

func waitText(secs int) string {
	if secs < 60 {
		return fmt.Sprintf("%d seconds", secs)
	}
	m := (secs + 59) / 60
	if m == 1 {
		return "a minute"
	}
	return fmt.Sprintf("%d minutes", m)
}
