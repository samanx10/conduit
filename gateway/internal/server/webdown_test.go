package server_test

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/lestrrat-go/jwx/v3/jwk"

	"github.com/samanx10/conduit/gateway/internal/server"
)

// webKeys is the web app's key set as the gateway caches it. down is a web
// app that hasn't answered since the gateway started: no keys loaded.
type webKeys struct {
	set  jwk.Set
	down atomic.Bool
}

func (k *webKeys) Keys(context.Context) (jwk.Set, error) {
	if k.down.Load() {
		return nil, errors.New(`resource "http://web/api/auth/jwks" is not ready`)
	}
	return k.set, nil
}

// The web app (another host in production) is down: the gateway keeps
// serving agents and API keys, stays ready and says the signing keys are
// missing, and a person's request answers 503 with a reason, never as if the
// token had been checked. When the keys load, people get in again.
func TestGatewayServesAgentsWhileTheWebAppIsDown(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, "search_documents")
	admin := e.humanToken(e.tenantA, "conduit-api")
	apiKey, _ := e.apiKey(e.tenantA, "user_it", "read")

	e.webKeys.down.Store(true)
	status, body := e.do("GET", "/v1/agents", admin, nil)
	if status != http.StatusServiceUnavailable || body["detail"] != server.KeysUnavailableDetail {
		t.Fatalf("a person's request without the web app's keys: %d %v", status, body)
	}
	if status, body := e.do("GET", "/me", admin, nil); status != http.StatusServiceUnavailable {
		t.Fatalf("/me without the keys: %d %v", status, body)
	}
	if status, body := e.do("GET", "/v1/agents", apiKey, nil); status != http.StatusOK {
		t.Fatalf("an API key doesn't need the web app: %d %v", status, body)
	}
	status, ready := e.do("GET", "/readyz", "", nil)
	if checks, _ := ready["checks"].(map[string]any); status != http.StatusOK || checks["signing_keys"] != "degraded" {
		t.Fatalf("readyz without the web app's keys: %d %v", status, ready)
	}
	// Agents: a token, then a tool call over /mcp.
	cs := e.session(e.agentToken(agent))
	if decision, payload := callTool(t, cs, "search_documents", map[string]any{"query": "refund policy"}, ""); decision != "ALLOWED" {
		t.Fatalf("an agent's call while the web app is down: %s %v", decision, payload)
	}

	e.webKeys.down.Store(false)
	if status, body := e.do("GET", "/v1/agents", admin, nil); status != http.StatusOK {
		t.Fatalf("after the keys load: %d %v", status, body)
	}
	status, ready = e.do("GET", "/readyz", "", nil)
	if checks, _ := ready["checks"].(map[string]any); status != http.StatusOK || checks["signing_keys"] != "ok" {
		t.Fatalf("readyz after the keys load: %d %v", status, ready)
	}
}
