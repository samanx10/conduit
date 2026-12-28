package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/auth"
)

// The approvals inbox (human tokens only; routes in routes_governance.go and
// routes_oversight.go). The tenant is the token's, so another workspace's
// call_id is a 404.

func (s *Server) approvalsReady(w http.ResponseWriter) bool {
	if s.gov == nil || s.gov.Approvals == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("Approvals are not configured"))
		return false
	}
	return true
}

// deciderOf is the person deciding: the token's subject, with the name and
// email it carries, stored for display ("Priya (priya@…)"). For an admin API
// key, Person is the key's creator, whom the self-approval checks compare.
func deciderOf(p auth.Principal) approvals.Decider {
	return approvals.Decider{ID: p.Subject, Name: p.Name, Email: p.Email, Person: p.Person()}
}

func (s *Server) listApprovals(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.approvalsReady(w) {
		return
	}
	q := r.URL.Query()
	f := approvals.Filter{Status: q.Get("status"), AgentID: q.Get("agent_id"), Tool: q.Get("tool")}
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
		writeJSON(w, http.StatusBadRequest, errorBody(
			"status must be pending, approved, rejected, expired, withdrawn, executing, execution_unknown or decided"))
		return
	}
	if err != nil {
		s.internalError(w, "list approvals", err, p)
		return
	}
	if calls == nil {
		calls = []approvals.Call{}
	}
	if err := s.markSelfApproval(r.Context(), p, calls); err != nil {
		s.internalError(w, "read workspace settings", err, p)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"approvals": calls, "next_cursor": nilIfEmpty(next), "pending_count": pending})
}

// approvalsCount is the inbox at a glance, for the nav badge and the "new
// held calls" pill: cheap, and polled every 15 s by every open tab.
func (s *Server) approvalsCount(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.approvalsReady(w) {
		return
	}
	c, err := s.gov.Approvals.Count(r.Context(), p.Tenant)
	if err != nil {
		s.internalError(w, "count approvals", err, p)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, c)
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
	one := []approvals.Call{call}
	if err := s.markSelfApproval(r.Context(), p, one); err != nil {
		s.internalError(w, "read workspace settings", err, p)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"approval": one[0]})
}

// markSelfApproval flags the pending calls this caller can't approve under
// guardSelfApproval's rule (their own agent's, with another admin around and
// self-approval off), so the inbox can disable Approve instead of refusing
// after the click. The guard on approve still decides.
func (s *Server) markSelfApproval(ctx context.Context, p auth.Principal, calls []approvals.Call) error {
	if s.store == nil || (p.Kind == auth.KindHuman && p.AdminCount <= 1) || !p.Role.AtLeast(auth.RoleAdmin) {
		return nil
	}
	person := p.Person()
	own := func(c approvals.Call) bool {
		return c.Status == "pending" && c.AgentCreatedBy != nil && *c.AgentCreatedBy == person
	}
	if !slices.ContainsFunc(calls, own) {
		return nil
	}
	ws, err := s.store.WorkspaceSettings(ctx, p.Tenant)
	if err != nil || ws.AllowSelfApproval {
		return err
	}
	for i := range calls {
		calls[i].SelfApprovalBlocked = own(calls[i])
	}
	return nil
}

func readReason(w http.ResponseWriter, r *http.Request, into any) (ok bool) {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(into); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, errorBody("Body must be JSON (an optional reason)"))
		return false
	}
	return true
}

func cleanReason(w http.ResponseWriter, reason string) (string, bool) {
	reason = strings.TrimSpace(reason)
	if len(reason) > 500 {
		writeJSON(w, http.StatusBadRequest, errorBody("Keep the reason under 500 characters"))
		return "", false
	}
	return reason, true
}

// decideApproval approves or rejects. The body may carry a reason and nothing
// else: an approval runs the stored arguments, never anything sent here.
func (s *Server) decideApproval(approve bool) HumanHandler {
	return func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		if !s.approvalsReady(w) {
			return
		}
		var body struct {
			Reason string `json:"reason"`
		}
		if !readReason(w, r, &body) {
			return
		}
		reason, ok := cleanReason(w, body.Reason)
		if !ok {
			return
		}
		call, err := s.gov.Approvals.Decide(r.Context(), p.Tenant, r.PathValue("id"), approve, deciderOf(p), reason)
		s.writeDecision(w, p, call, err)
	}
}

func (s *Server) writeDecision(w http.ResponseWriter, p auth.Principal, call approvals.Call, err error) {
	switch {
	case errors.Is(err, approvals.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errorBody("No such held call"))
	case errors.Is(err, approvals.ErrDecided):
		writeJSON(w, http.StatusConflict, map[string]any{"detail": "This call is already " + statusWords(call.Status), "approval": call})
	case errors.Is(err, approvals.ErrRunnerOffline):
		writeJSON(w, http.StatusConflict, map[string]any{"detail": "Open the MCP client on the machine hosting this tool, then approve again.", "code": "RUNNER_OFFLINE", "approval": call})
	case errors.Is(err, approvals.ErrUnavailable):
		writeJSON(w, http.StatusConflict, map[string]any{
			"detail":   "The agent no longer holds a grant for " + call.Tool + ", so it can't run. Reject it instead.",
			"approval": call,
		})
	case errors.Is(err, approvals.ErrToolChanged):
		writeJSON(w, http.StatusConflict, map[string]any{
			"detail": call.Tool + " changed since this call was made, so approving it would run something else. " +
				"Reject it; the agent can ask again.",
			"code":     approvals.CodeToolChanged,
			"approval": call,
		})
	case errors.Is(err, approvals.ErrSelfApproval):
		writeJSON(w, http.StatusConflict, map[string]any{
			"detail":   "You created this agent, and this workspace's rule for " + call.Tool + " needs someone else to approve it. Ask another admin.",
			"code":     CodeSelfApproval,
			"approval": call,
		})
	case err != nil:
		s.internalError(w, "decide approval", err, p)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"approval": call})
	}
}

func statusWords(status string) string {
	switch status {
	case approvals.StatusExecuting:
		return "approved and running"
	case approvals.StatusExecutionUnknown:
		return "approved, with an unknown outcome"
	default:
		return status
	}
}

// maxBulkReject bounds one "Reject selected".
const maxBulkReject = 100

// rejectMany rejects several pending calls with one reason ("Reject
// selected", for a flood of injected calls). Each call is decided on its own,
// exactly once, like a single reject; the answer lists what happened to each.
func (s *Server) rejectMany(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.approvalsReady(w) {
		return
	}
	var body struct {
		CallIDs []string `json:"call_ids"`
		Reason  string   `json:"reason"`
	}
	if !readReason(w, r, &body) {
		return
	}
	reason, ok := cleanReason(w, body.Reason)
	if !ok {
		return
	}
	if len(body.CallIDs) == 0 || len(body.CallIDs) > maxBulkReject {
		writeJSON(w, http.StatusBadRequest, errorBody("Send 1 to "+strconv.Itoa(maxBulkReject)+" call_ids"))
		return
	}
	type outcome struct {
		CallID string `json:"call_id"`
		Status string `json:"status"`
		Error  string `json:"error,omitempty"`
	}
	out := make([]outcome, 0, len(body.CallIDs))
	rejected := 0
	seen := map[string]bool{}
	for _, id := range body.CallIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		call, err := s.gov.Approvals.Decide(r.Context(), p.Tenant, id, false, deciderOf(p), reason)
		o := outcome{CallID: id, Status: call.Status}
		switch {
		case err == nil:
			rejected++
		case errors.Is(err, approvals.ErrNotFound):
			o.Error = "not found"
		case errors.Is(err, approvals.ErrDecided):
			o.Error = "already " + statusWords(call.Status)
		default:
			s.log.Error("bulk reject", "error", err, "call_id", id, "tenant", p.Tenant)
			o.Error = "could not reject"
		}
		out = append(out, o)
	}
	writeJSON(w, http.StatusOK, map[string]any{"rejected": rejected, "results": out})
}

// rerequestApproval asks again for a call whose outcome is unknown: a new
// held call with the same arguments, which needs a fresh approval.
func (s *Server) rerequestApproval(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.approvalsReady(w) {
		return
	}
	call, err := s.gov.Approvals.Rerequest(r.Context(), p.Tenant, r.PathValue("id"), deciderOf(p))
	switch {
	case errors.Is(err, approvals.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errorBody("No such held call"))
	case errors.Is(err, approvals.ErrNotRetryable):
		writeJSON(w, http.StatusConflict, map[string]any{
			"detail":   "Only a call whose outcome is unknown can be re-requested; this one is " + statusWords(call.Status) + ".",
			"approval": call})
	case errors.Is(err, approvals.ErrUnavailable):
		writeJSON(w, http.StatusConflict, map[string]any{
			"detail": "The agent no longer holds a grant for " + call.Tool + ", so it can't be asked again.", "approval": call})
	case err != nil:
		s.internalError(w, "re-request approval", err, p)
	default:
		writeJSON(w, http.StatusCreated, map[string]any{"approval": call})
	}
}
