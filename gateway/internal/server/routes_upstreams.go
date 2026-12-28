package server

import (
	"errors"
	"net/http"

	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/upstream"
)

// A workspace's own MCP servers (Phase 11, C2): connect one, read its tools,
// review them. A tool then works like any other: grant it, set a policy, see
// its calls in the audit log.
//
//	GET    /v1/upstreams              the workspace's servers
//	POST   /v1/upstreams              connect one and read its tools
//	GET    /v1/upstreams/{id}         one, with its tools
//	PATCH  /v1/upstreams/{id}         name, url, auth, enabled
//	DELETE /v1/upstreams/{id}         it, its tools, their grants and policies
//	DELETE /v1/upstreams/{id}/managed stop managing it in code
//	POST   /v1/upstreams/{id}/sync    read its tools again now
//	POST   /v1/upstreams/{id}/review  accept definitions and set their risk

const upstreamBodyLimit = 64 << 10

func (s *Server) registerUpstreams(rt *router) {
	rt.handle("GET /v1/upstreams", auth.RoleDemo, s.withTenant(s.withUpstreams(s.listUpstreams)))
	rt.handle("POST /v1/upstreams", auth.RoleAdmin, s.withTenant(s.withUpstreams(s.addUpstream)))
	rt.handle("GET /v1/upstreams/{id}", auth.RoleDemo, s.withTenant(s.withUpstreams(s.getUpstream)))
	rt.handle("PATCH /v1/upstreams/{id}", auth.RoleAdmin, s.withTenant(s.withUpstreams(s.updateUpstream)))
	rt.handle("DELETE /v1/upstreams/{id}", auth.RoleAdmin, s.withTenant(s.withUpstreams(s.deleteUpstream)))
	rt.handle("DELETE /v1/upstreams/{id}/managed", auth.RoleAdmin, s.withTenant(s.withUpstreams(s.unmanageUpstream)))
	rt.handle("POST /v1/upstreams/{id}/sync", auth.RoleAdmin, s.withTenant(s.withUpstreams(s.syncUpstream)))
	rt.handle("POST /v1/upstreams/{id}/review", auth.RoleAdmin, s.withTenant(s.withUpstreams(s.reviewUpstream)))
}

func (s *Server) withUpstreams(next HumanHandler) HumanHandler {
	return func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		if s.upstreams == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"detail": "MCP servers are switched off on this gateway (UPSTREAMS_ENABLED).", "code": "UPSTREAMS_DISABLED"})
			return
		}
		next(w, r, p)
	}
}

// shown hides the full URL from people who can't change it: some servers put
// a key in the path.
func shown(srv upstream.Server, p auth.Principal) upstream.Server {
	if !p.Role.AtLeast(auth.RoleAdmin) {
		srv.URL = ""
	}
	return srv
}

func (s *Server) upstreamError(w http.ResponseWriter, what string, err error, p auth.Principal) {
	var bad upstream.Invalid
	refuse := func(status int, code, detail string) {
		writeJSON(w, status, map[string]string{"detail": detail, "code": code})
	}
	switch {
	case errors.As(err, &bad):
		refuse(http.StatusBadRequest, "INVALID", bad.Error())
	case errors.Is(err, store.ErrNotFound):
		refuse(http.StatusNotFound, "NOT_FOUND", "No such MCP server or tool")
	case errors.Is(err, upstream.ErrSlugTaken):
		refuse(http.StatusConflict, "NAME_TAKEN", "This workspace already has a server with that short name. Choose another.")
	case errors.Is(err, upstream.ErrLimit):
		refuse(http.StatusConflict, "LIMIT", "This workspace has as many MCP servers as it may. Remove one first.")
	case errors.Is(err, upstream.ErrSyncing):
		w.Header().Set("Retry-After", "10")
		refuse(http.StatusTooManyRequests, "SYNCING", "This server was synced a moment ago. Try again in 10 seconds.")
	case errors.Is(err, upstream.ErrChanged):
		refuse(http.StatusConflict, "TOOL_CHANGED", "A tool changed since you loaded this page. Reload it and look at the new definition. Nothing was saved.")
	case errors.Is(err, upstream.ErrNoSecretsKey):
		refuse(http.StatusConflict, "NO_SECRETS_KEY", "This gateway can't store a credential: its operator has to set CONDUIT_SECRETS_KEY.")
	default:
		s.internalError(w, what, err, p)
	}
}

func (s *Server) listUpstreams(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	list, err := s.upstreams.List(r.Context(), p.Tenant)
	if err != nil {
		s.upstreamError(w, "list MCP servers", err, p)
		return
	}
	out := make([]upstream.Server, 0, len(list))
	for _, srv := range list {
		out = append(out, shown(srv, p))
	}
	writeJSON(w, http.StatusOK, map[string]any{"upstreams": out})
}

// writeUpstream answers with the server as it is now, and with what a sync
// did when there was one.
func (s *Server) writeUpstream(w http.ResponseWriter, r *http.Request, p auth.Principal, status int, id string, synced *upstream.Synced) {
	srv, tools, err := s.upstreams.Get(r.Context(), p.Tenant, id)
	if err != nil {
		s.upstreamError(w, "read the MCP server", err, p)
		return
	}
	if tools == nil {
		tools = []upstream.Tool{}
	}
	body := map[string]any{"upstream": shown(srv, p), "tools": tools}
	if synced != nil {
		body["sync"] = synced
	}
	writeJSON(w, status, body)
}

func (s *Server) getUpstream(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	s.writeUpstream(w, r, p, http.StatusOK, r.PathValue("id"), nil)
}

func (s *Server) addUpstream(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var in upstream.Input
	if !decodeBody(w, r, upstreamBodyLimit, &in) {
		return
	}
	id, synced, err := s.upstreams.Add(r.Context(), p.Tenant, in, actorOf(p))
	if id == "" {
		s.upstreamError(w, "add the MCP server", err, p)
		return
	}
	// Saved. If it couldn't be read, its status says why.
	s.logSync(err, p)
	s.writeUpstream(w, r, p, http.StatusCreated, id, &synced)
}

func (s *Server) updateUpstream(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var in upstream.Patch
	if !decodeBody(w, r, upstreamBodyLimit, &in) {
		return
	}
	id := r.PathValue("id")
	if err := s.upstreams.Update(r.Context(), p.Tenant, id, in, actorOf(p)); err != nil {
		s.upstreamError(w, "change the MCP server", err, p)
		return
	}
	if in.URL != nil || in.Auth != nil || (in.Enabled != nil && *in.Enabled) {
		_, err := s.upstreams.SyncNow(r.Context(), p.Tenant, id)
		s.logSync(err, p)
	}
	s.writeUpstream(w, r, p, http.StatusOK, id, nil)
}

func (s *Server) deleteUpstream(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if err := s.upstreams.Delete(r.Context(), p.Tenant, r.PathValue("id"), actorOf(p)); err != nil {
		s.upstreamError(w, "remove the MCP server", err, p)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) unmanageUpstream(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	id := r.PathValue("id")
	err := s.upstreams.Unmanage(r.Context(), p.Tenant, id, actorOf(p))
	switch {
	case errors.Is(err, store.ErrNotManaged):
		configProblem(w, http.StatusConflict, "not_managed", "", "This server is not managed in code.")
	case err != nil:
		s.upstreamError(w, "stop managing the server in code", err, p)
	default:
		s.writeUpstream(w, r, p, http.StatusOK, id, nil)
	}
}

func (s *Server) syncUpstream(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	id := r.PathValue("id")
	synced, err := s.upstreams.SyncNow(r.Context(), p.Tenant, id)
	var failed *upstream.Error
	if err != nil && !errors.As(err, &failed) {
		s.upstreamError(w, "sync the MCP server", err, p)
		return
	}
	s.writeUpstream(w, r, p, http.StatusOK, id, &synced)
}

func (s *Server) reviewUpstream(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var body struct {
		Tools []upstream.Review `json:"tools"`
	}
	if !decodeBody(w, r, upstreamBodyLimit, &body) {
		return
	}
	id := r.PathValue("id")
	if err := s.upstreams.Review(r.Context(), p.Tenant, id, body.Tools, actorOf(p)); err != nil {
		s.upstreamError(w, "review the tools", err, p)
		return
	}
	s.writeUpstream(w, r, p, http.StatusOK, id, nil)
}

// logSync logs a sync that failed for a reason the server's status won't show.
func (s *Server) logSync(err error, p auth.Principal) {
	var failed *upstream.Error
	if err != nil && !errors.As(err, &failed) && !errors.Is(err, upstream.ErrSyncing) {
		s.log.Error("sync an MCP server", "error", err, "tenant", p.Tenant)
	}
}
