package server

import (
	"net/http"

	"github.com/samanx10/conduit/gateway/internal/mcp"
)

// Discovery documents (Phase 8 W2, audit CBE-02, XDX-01).
//
//	GET /.well-known/conduit                                  where the web app, /mcp and the token endpoint are
//	GET /.well-known/oauth-protected-resource/mcp             RFC 9728, for the resource <public>/mcp
//	GET /.well-known/oauth-authorization-server/oauth         RFC 8414, for the issuer <public>/oauth
//
// The authorization server's issuer is <public>/oauth, not the bare origin,
// so its metadata lives under the path-inserted URL above and nothing answers
// at /.well-known/oauth-authorization-server itself. That is deliberate: a
// client given a static header for /mcp/key must find no OAuth metadata for
// the origin, or some start an OAuth sign-in and drop the header (ADR-010).
// Only client_credentials is offered; there is no authorization endpoint and
// no dynamic registration, because agents are created by people in Conduit.
func (s *Server) registerWellKnown(rt *router) {
	rt.public("GET /.well-known/conduit", s.wellKnownConduit)
	rt.public("GET /.well-known/oauth-protected-resource/mcp", s.protectedResource)
	rt.public("GET /.well-known/oauth-authorization-server/oauth", s.authorizationServer)
}

func (s *Server) wellKnownConduit(w http.ResponseWriter, _ *http.Request) {
	u := s.connectURLs()
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, http.StatusOK, map[string]any{
		"web_url":     u.Web,
		"gateway_url": u.Gateway,
		"mcp_url":     u.MCP,
		"mcp_key_url": u.MCPKey,
		"token_url":   u.Token,
		"version":     mcp.Version,
	})
}

func (s *Server) issuer() string { return s.connectURLs().Gateway + "/oauth" }

func (s *Server) protectedResource(w http.ResponseWriter, _ *http.Request) {
	u := s.connectURLs()
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 u.MCP,
		"authorization_servers":    []string{s.issuer()},
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "Conduit",
		"resource_documentation":   u.Web + "/app/agents",
	})
}

func (s *Server) authorizationServer(w http.ResponseWriter, _ *http.Request) {
	u := s.connectURLs()
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                s.issuer(),
		"token_endpoint":                        u.Token,
		"jwks_uri":                              u.Gateway + "/.well-known/jwks.json",
		"grant_types_supported":                 []string{"client_credentials"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
		"response_types_supported":              []string{},
		"service_documentation":                 u.Web + "/app/agents",
	})
}
