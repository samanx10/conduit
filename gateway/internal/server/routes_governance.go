package server

import "net/http"

// registerGovernance mounts the governed tool path and its admin surface:
// /mcp, /oauth/token, /.well-known/jwks.json, agents, grants, approvals and
// the audit log. Empty until the MCP pipeline lands.
//
// Human tokens (aud=conduit-api) must never reach /mcp, and agent tokens
// (aud=conduit) must never reach approval endpoints.
func (s *Server) registerGovernance(mux *http.ServeMux) {
	// Phase 3 adds: mux.HandleFunc("POST /mcp", ...), etc.
	_ = mux
}
