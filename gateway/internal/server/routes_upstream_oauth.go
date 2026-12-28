package server

import (
	"net/http"

	"github.com/samanx10/conduit/gateway/internal/auth"
)

func (s *Server) registerUpstreamOAuth(rt *router) {
	rt.handle("POST /v1/upstreams/{id}/oauth/start", auth.RoleAdmin, s.withTenant(s.withUpstreams(s.startUpstreamOAuth)))
	rt.handle("POST /v1/upstreams/oauth/complete", auth.RoleAdmin, s.withTenant(s.withUpstreams(s.finishUpstreamOAuth)))
}

func (s *Server) startUpstreamOAuth(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if p.Kind != auth.KindHuman {
		writeJSON(w, http.StatusForbidden, errorBody("Sign in to Conduit to connect this account."))
		return
	}
	var b struct {
		Browser      string
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if !decodeBody(w, r, 16<<10, &b) {
		return
	}
	target, err := s.upstreams.StartOAuth(r.Context(), p.Tenant, r.PathValue("id"), p.Subject, b.Browser, b.ClientID, b.ClientSecret)
	if err != nil {
		s.upstreamError(w, "start upstream sign-in", err, p)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"url": target})
}

func (s *Server) finishUpstreamOAuth(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if p.Kind != auth.KindHuman {
		writeJSON(w, http.StatusForbidden, errorBody("Sign in to Conduit to connect this account."))
		return
	}
	var b struct{ State, Browser, Code, Issuer string }
	if !decodeBody(w, r, 16<<10, &b) {
		return
	}
	id, err := s.upstreams.FinishOAuth(r.Context(), p.Tenant, b.State, b.Browser, b.Code, b.Issuer, actorOf(p))
	if err != nil {
		s.upstreamError(w, "finish upstream sign-in", err, p)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"id": id})
}
