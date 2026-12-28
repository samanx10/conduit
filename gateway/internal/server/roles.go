package server

import (
	"net/http"
	"strings"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/auth"
)

// Route gating (Phase 8 W1, contract K1; audit CPR-01, CBE-09).
//
// Every route is registered through a router, never on the mux directly: a
// /v1 route with router.handle, which takes the least role the route needs,
// and an unauthenticated one with router.public. The router keeps the list,
// and TestRouteRoleTable compares it with the table in roles_test.go, so a new
// route without a reviewed role fails the build's tests.
//
// The least role per route follows assumption A3:
//
//	auth.RoleDemo    any signed-in person, the read-only demo included: reads,
//	                 search, the retrieval debugger and answers
//	auth.RoleMember  changes members may make: uploading a document
//	auth.RoleAdmin   agents, grants, tools, the model key, channels, policies,
//	                 API keys, members, deleting a document, approve and reject
//	auth.RoleOwner   deleting the workspace, transferring ownership

// HumanHandler is a handler behind requireHuman: it gets the verified caller.
type HumanHandler func(http.ResponseWriter, *http.Request, auth.Principal)

// RouteRule is one registered route and the least role it needs. MinRole is
// empty for a public route (no human token: health, OAuth, JWKS, /mcp).
type RouteRule struct {
	Pattern string
	MinRole auth.Role
}

type router struct {
	s     *Server
	mux   *http.ServeMux
	rules []RouteRule
}

// handle registers a human route: verify the token (requireHuman), then
// refuse anyone below min (requireRole). Handlers that need a workspace still
// wrap themselves in withTenant.
func (rt *router) handle(pattern string, min auth.Role, h HumanHandler) {
	if !min.Valid() {
		panic("route " + pattern + ": unknown role " + string(min))
	}
	rt.rules = append(rt.rules, RouteRule{Pattern: pattern, MinRole: min})
	rt.mux.HandleFunc(pattern, rt.s.requireHuman(rt.s.requireOpen(rt.s.requireRole(min, rt.s.limitCLIKey(pattern, h)))))
}

// public registers a route with no human token. Each one is listed in
// publicRoutes in roles_test.go.
func (rt *router) public(pattern string, h http.HandlerFunc) {
	rt.rules = append(rt.rules, RouteRule{Pattern: pattern})
	rt.mux.HandleFunc(pattern, h)
}

// Routes lists every registered route and its least role, in registration
// order. Call it after Handler.
func (s *Server) Routes() []RouteRule { return append([]RouteRule(nil), s.routes...) }

// CodeForbiddenRole is the `code` of a 403 for a caller whose role is too low.
const CodeForbiddenRole = "FORBIDDEN_ROLE"

// demoReadOnly is what a demo sign-in gets on any change. Every visitor shares
// the demo workspace, so one of them must not be able to revoke its agents,
// decide its held calls or swap its model key for everyone else.
const demoReadOnly = "The demo workspace is read-only. Sign up to make changes."

// requireRole refuses a caller below min with 403 FORBIDDEN_ROLE:
//
//	{"detail": "...", "code": "FORBIDDEN_ROLE", "role": "member", "required_role": "admin"}
//
// A demo sign-in is below every role but RoleDemo, so it can read and never
// change anything.
func (s *Server) requireRole(min auth.Role, next HumanHandler) HumanHandler {
	return func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		if p.Role.AtLeast(min) {
			next(w, r, p)
			return
		}
		writeJSON(w, http.StatusForbidden, forbiddenRole(p, min))
	}
}

func forbiddenRole(p auth.Principal, need auth.Role) map[string]string {
	have := p.Role
	detail := "You need the " + string(need) + " role to do this. Ask a workspace admin."
	switch {
	case p.Kind == auth.KindAPIKey && need == auth.RoleOwner:
		detail = "Only the workspace owner can do this, and API keys never act as the owner."
	case p.Kind == auth.KindAPIKey:
		detail = "This API key's scope doesn't allow this. Create a key with a wider scope."
	case have == auth.RoleDemo:
		detail = demoReadOnly
	case need == auth.RoleOwner:
		detail = "Only the workspace owner can do this."
	}
	return map[string]string{
		"detail": detail, "code": CodeForbiddenRole,
		"role": string(have), "required_role": string(need),
	}
}

// actorOf is who an admin event names: the token's subject and display name.
func actorOf(p auth.Principal) adminlog.Actor {
	name := p.DisplayName()
	if name == p.Subject {
		name = ""
	}
	return adminlog.Actor{ID: p.Subject, Name: strings.TrimSpace(name)}
}
