package server

import (
	"io"
	"log/slog"
	"strings"
	"testing"
)

// A write is refused unless cliWrites names it, so a new route is closed to
// the CLI's key until someone opens it.
func TestCLIKeyRoutes(t *testing.T) {
	api := New(nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	api.Handler()

	registered := map[string]bool{}
	for _, r := range api.Routes() {
		registered[r.Pattern] = true
	}
	for pattern := range cliWrites {
		if !registered[pattern] {
			t.Errorf("cliWrites names %s, which is not registered", pattern)
		}
	}
	// What the key must never reach, however the lists change.
	for pattern := range registered {
		decides := strings.Contains(pattern, "/approvals") || strings.Contains(pattern, "/policies") ||
			strings.Contains(pattern, "/api-keys") || strings.Contains(pattern, "/settings") ||
			strings.Contains(pattern, "/cli/logins/") || strings.Contains(pattern, "/config/apply") ||
			strings.HasSuffix(pattern, " /v1/workspace")
		method, _, _ := strings.Cut(pattern, " ")
		if decides && method != "GET" && cliKeyMay(pattern, method) {
			t.Errorf("a CLI key may %s", pattern)
		}
	}
	for _, pattern := range []string{"GET /v1/policies", "GET /v1/settings/api-keys", "GET /v1/settings/notifications",
		"GET /v1/workspace/settings", "GET /v1/cli/logins/{code}"} {
		if !registered[pattern] || cliKeyMay(pattern, "GET") {
			t.Errorf("a CLI key may read %s", pattern)
		}
	}
	for _, pattern := range []string{"GET /v1/upstreams/{id}", "GET /v1/tools", "GET /v1/agents", "GET /v1/approvals"} {
		if !registered[pattern] || !cliKeyMay(pattern, "GET") {
			t.Errorf("a CLI key can't read %s", pattern)
		}
	}
}
