package server_test

import (
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/lestrrat-go/jwx/v3/jwt"

	"github.com/samanx10/conduit/gateway/internal/ratelimit"
)

func (e *env) roleToken(tenant, role string) string {
	now := time.Now()
	tok, _ := jwt.NewBuilder().Issuer(humanIssuer).Audience([]string{"conduit-api"}).Subject("user_demo").
		IssuedAt(now).Expiration(now.Add(5*time.Minute)).Claim("role", role).Claim("tenant", tenant).Build()
	key, _ := jwk.Import(e.human)
	_ = key.Set(jwk.KeyIDKey, "web")
	signed, err := jwt.Sign(tok, jwt.WithKey(jwa.EdDSA(), key))
	if err != nil {
		e.t.Fatal(err)
	}
	return string(signed)
}

// The demo workspace is shared by every visitor: a demo sign-in reads, never writes.
func TestDemoSignInIsReadOnly(t *testing.T) {
	e := newEnv(t, ratelimit.Limit{PerMinute: 1000, Burst: 1000})
	demo := e.roleToken(e.tenantA, "demo")
	admin := e.roleToken(e.tenantA, "admin")
	agent := e.createAgent(e.tenantA)

	mutating := []struct{ method, path string }{
		{"POST", "/v1/approvals/call_x/approve"},
		{"POST", "/v1/approvals/call_x/reject"},
		{"POST", "/v1/agents"},
		{"POST", "/v1/agents/" + agent.id + "/revoke"},
		{"POST", "/v1/grants"},
		{"DELETE", "/v1/grants"},
		{"PUT", "/v1/settings/model-key"},
		{"DELETE", "/v1/settings/model-key"},
		{"POST", "/v1/documents"},
		{"DELETE", "/v1/documents/00000000-0000-0000-0000-000000000000"},
	}
	for _, m := range mutating {
		status, body := e.do(m.method, m.path, demo, map[string]any{"name": "x"})
		if status != 403 || body["detail"] != "The demo workspace is read-only. Sign up to make changes." ||
			body["code"] != "FORBIDDEN_ROLE" || body["role"] != "demo" {
			t.Errorf("demo %s %s: got %d %v", m.method, m.path, status, body)
		}
		if status, body := e.do(m.method, m.path, admin, map[string]any{}); status == 403 {
			t.Errorf("admin %s %s: got 403 %v", m.method, m.path, body)
		}
	}
	for _, path := range []string{"/v1/agents", "/v1/grants", "/v1/audit"} {
		if status, body := e.do("GET", path, demo, nil); status != 200 {
			t.Errorf("demo GET %s: got %d %v", path, status, body)
		}
	}
}
