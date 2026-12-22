package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/auth"
)

// The approvals inbox (human tokens only; routes in routes_governance.go).
// The tenant is the token's, so another workspace's call_id is a 404.

func (s *Server) approvalsReady(w http.ResponseWriter) bool {
	if s.gov == nil || s.gov.Approvals == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("Approvals are not configured"))
		return false
	}
	return true
}

func (s *Server) listApprovals(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.approvalsReady(w) {
		return
	}
	q := r.URL.Query()
	f := approvals.Filter{Status: q.Get("status")}
	if v := q.Get("cursor"); v != "" {
		c, err := strconv.ParseInt(v, 10, 64)
		if err != nil || c <= 0 {
			writeJSON(w, http.StatusBadRequest, errorBody("Bad cursor"))
			return
		}
		f.Cursor = c
	}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	calls, next, pending, err := s.gov.Approvals.List(r.Context(), p.Tenant, f)
	if errors.Is(err, approvals.ErrBadFilter) {
		writeJSON(w, http.StatusBadRequest, errorBody("status must be pending, approved, rejected, expired or decided"))
		return
	}
	if err != nil {
		s.internalError(w, "list approvals", err, p)
		return
	}
	if calls == nil {
		calls = []approvals.Call{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"approvals": calls, "next_cursor": nilIfEmpty(next), "pending_count": pending})
}

func (s *Server) getApproval(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.approvalsReady(w) {
		return
	}
	call, err := s.gov.Approvals.Get(r.Context(), p.Tenant, r.PathValue("id"))
	if errors.Is(err, approvals.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, errorBody("No such held call"))
		return
	}
	if err != nil {
		s.internalError(w, "read approval", err, p)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"approval": call})
}

// decideApproval approves or rejects. The body may carry a reason and nothing
// else: an approval runs the stored arguments, never anything sent here.
func (s *Server) decideApproval(approve bool) func(http.ResponseWriter, *http.Request, auth.Principal) {
	return func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		if !s.approvalsReady(w) {
			return
		}
		var body struct {
			Reason string `json:"reason"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, errorBody("Body must be JSON (an optional reason)"))
			return
		}
		reason := strings.TrimSpace(body.Reason)
		if len(reason) > 500 {
			writeJSON(w, http.StatusBadRequest, errorBody("Keep the reason under 500 characters"))
			return
		}
		call, err := s.gov.Approvals.Decide(r.Context(), p.Tenant, r.PathValue("id"), approve, p.Subject, reason)
		switch {
		case errors.Is(err, approvals.ErrNotFound):
			writeJSON(w, http.StatusNotFound, errorBody("No such held call"))
		case errors.Is(err, approvals.ErrDecided):
			writeJSON(w, http.StatusConflict, map[string]any{"detail": "This call is already " + call.Status, "approval": call})
		case errors.Is(err, approvals.ErrUnavailable):
			writeJSON(w, http.StatusConflict, map[string]any{
				"detail":   "The agent no longer holds a grant for " + call.Tool + ", so it can't run. Reject it instead.",
				"approval": call,
			})
		case err != nil:
			s.internalError(w, "decide approval", err, p)
		default:
			writeJSON(w, http.StatusOK, map[string]any{"approval": call})
		}
	}
}
