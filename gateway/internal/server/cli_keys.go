package server

import (
	"net/http"

	"github.com/samanx10/conduit/gateway/internal/auth"
)

// What the key `conduit init` signs in with may do (Phase 11, C3). It sets up
// servers, an agent and its grants, and nothing that decides a held call or
// changes who may decide one.
//
// It fails closed: a write it isn't listed for is refused, so a new route is
// closed to it until someone adds it here. TestCLIKeyRoutes keeps every write
// route in exactly one of the two lists.

// cliWrites are the changes a CLI key may make.
var cliWrites = map[string]bool{
	"POST /v1/runners":               true,
	"POST /v1/upstreams":             true,
	"PATCH /v1/upstreams/{id}":       true,
	"POST /v1/upstreams/{id}/sync":   true,
	"POST /v1/upstreams/{id}/review": true,
	"POST /v1/agents":                true,
	"PUT /v1/agents/{id}/grants":     true,
	"POST /v1/agents/{id}/mcp-keys":  true,
}

// cliNoReads are reads a CLI key has no business with.
var cliNoReads = []string{
	"GET /v1/policies", "GET /v1/settings", "GET /v1/workspace/settings", "GET /v1/cli",
}

// CodeCLIKeyNotAllowed is the `code` of a 403 for a CLI key.
const CodeCLIKeyNotAllowed = "CLI_KEY_NOT_ALLOWED"

func cliKeyMay(pattern, method string) bool {
	if method == http.MethodGet {
		for _, p := range cliNoReads {
			if pattern == p || (len(pattern) > len(p) && pattern[:len(p)+1] == p+"/") {
				return false
			}
		}
		return true
	}
	return cliWrites[pattern]
}

func (s *Server) limitCLIKey(pattern string, next HumanHandler) HumanHandler {
	return func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		if p.CLIKey && !cliKeyMay(pattern, r.Method) {
			writeJSON(w, http.StatusForbidden, map[string]string{
				"detail": "The CLI's sign-in can't do this. Do it in the dashboard, or with an API key from Settings.",
				"code":   CodeCLIKeyNotAllowed})
			return
		}
		next(w, r, p)
	}
}
