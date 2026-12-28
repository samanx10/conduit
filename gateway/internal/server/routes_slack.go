package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/audit"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/notify"
)

func (s *Server) registerSlack(rt *router) {
	rt.public("POST /v1/slack/actions", func(w http.ResponseWriter, r *http.Request) {
		if s.ov == nil || s.ov.Notify == nil {
			http.NotFound(w, r)
			return
		}
		s.ov.Notify.SlackActions(w, r)
	})
	rt.handle("POST /v1/slack/install", auth.RoleAdmin, s.withTenant(s.humanSlack(s.startSlack)))
	rt.handle("POST /v1/slack/install/complete", auth.RoleAdmin, s.withTenant(s.humanSlack(s.finishSlack)))
	rt.handle("GET /v1/slack/link/{code}", auth.RoleMember, s.withTenant(s.humanSlack(s.readSlackLink)))
	rt.handle("POST /v1/slack/link/{code}", auth.RoleMember, s.withTenant(s.humanSlack(s.confirmSlackLink)))
}

func (s *Server) humanSlack(next HumanHandler) HumanHandler {
	return func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		if p.Kind != auth.KindHuman {
			writeJSON(w, http.StatusForbidden, errorBody("Sign in to Conduit to connect Slack."))
			return
		}
		if s.ov == nil || s.ov.Notify == nil || !s.ov.Notify.SlackEnabled() {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("Interactive Slack approvals are unavailable."))
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next(w, r, p)
	}
}

func (s *Server) startSlack(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var b struct{ Browser string }
	if !decodeBody(w, r, 4096, &b) {
		return
	}
	dest, err := s.ov.Notify.StartSlack(r.Context(), p.Tenant, p.Subject, b.Browser)
	if err != nil {
		s.slackError(w, p, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": dest})
}

func (s *Server) finishSlack(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var b struct{ State, Code, Browser string }
	if !decodeBody(w, r, 8192, &b) {
		return
	}
	if err := s.ov.Notify.FinishSlack(r.Context(), p.Tenant, b.State, b.Code, b.Browser, actorOf(p)); err != nil {
		s.slackError(w, p, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) readSlackLink(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	identity, err := s.ov.Notify.SlackLink(r.Context(), p.Tenant, r.PathValue("code"))
	if err != nil {
		s.slackError(w, p, err)
		return
	}
	writeJSON(w, http.StatusOK, identity)
}

func (s *Server) confirmSlackLink(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if err := s.ov.Notify.ConfirmSlackLink(r.Context(), p.Tenant, p.Subject, r.PathValue("code")); err != nil {
		s.slackError(w, p, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) slackError(w http.ResponseWriter, p auth.Principal, err error) {
	if errors.Is(err, notify.ErrSlackInput) {
		writeJSON(w, http.StatusBadRequest, errorBody("This Slack request is invalid or expired. Start again in Slack or Settings."))
		return
	}
	s.internalError(w, "Slack integration", err, p)
}

func (s *Server) DecideSlack(ctx context.Context, d notify.SlackDecision) (string, error) {
	closed, err := s.workspaceClosed(ctx, d.Tenant)
	if err != nil {
		return "", err
	}
	if closed {
		return "This workspace is closed.", nil
	}
	held := s.gov.Approvals
	call, err := held.Get(ctx, d.Tenant, d.CallID)
	if errors.Is(err, approvals.ErrNotFound) {
		return "This approval is no longer available.", nil
	}
	if err != nil {
		return "", err
	}
	if call.Status != approvals.StatusPending {
		return "This call is already " + statusWords(call.Status) + ".", nil
	}
	if d.Approve {
		if d.Hash == "" || notify.ApprovalArgsHash(call.Args, audit.Redact(call.Args)) != d.Hash {
			return "Review the full arguments in Conduit before approving.", nil
		}
		p := auth.Principal{Kind: auth.KindHuman, Tenant: d.Tenant, Subject: d.User, AdminCount: d.AdminCount}
		err = s.checkApprovalCreator(ctx, p, d.CallID)
		if errors.Is(err, approvals.ErrSelfApproval) {
			return "Another workspace admin needs to approve this call.", nil
		}
		if err != nil {
			return "", err
		}
	}
	call, err = held.Decide(ctx, d.Tenant, d.CallID, d.Approve, approvals.Decider{ID: d.User, ViaSlack: true}, d.Reason)
	switch {
	case err == nil:
		return "This call is " + statusWords(call.Status) + ".", nil
	case errors.Is(err, approvals.ErrDecided):
		return "This call is already " + statusWords(call.Status) + ".", nil
	case errors.Is(err, approvals.ErrSelfApproval):
		return "Another workspace admin needs to approve this call.", nil
	case errors.Is(err, approvals.ErrRunnerOffline):
		return "The local runner is offline. Open its MCP client and try again.", nil
	case errors.Is(err, approvals.ErrNotFound), errors.Is(err, approvals.ErrUnavailable), errors.Is(err, approvals.ErrToolChanged):
		return "This call could not be decided. Open it in Conduit for details.", nil
	default:
		return "", err
	}
}
