package server_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/lestrrat-go/jwx/v3/jwt"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/ratelimit"
	"github.com/samanx10/conduit/gateway/internal/server"
)

// wantRoles is the reviewed role table (assumption A3): every route the
// gateway registers, and the least role it needs. "" is a public route, with
// no human token. TestRouteRoleTable fails on a registered route that is not
// here, so a new route can't ship without someone choosing its role.
var wantRoles = map[string]auth.Role{
	"GET /healthz":               "",
	"GET /livez":                 "",
	"GET /readyz":                "",
	"GET /metrics":               "",
	"POST /oauth/token":          "",
	"GET /.well-known/jwks.json": "",
	"/mcp":                       "",
	// W2: MCP for static-key clients and the discovery documents.
	"/mcp/key":                 "",
	"GET /.well-known/conduit": "",
	// Signing the CLI in (routes_cli.go): no credential exists yet.
	"POST /v1/runner/poll":                              "",
	"POST /v1/runner/results/{id}":                      "",
	"POST /v1/runner/sync/{id}":                         "",
	"POST /v1/slack/actions":                            "",
	"POST /v1/cli/logins":                               "",
	"POST /v1/cli/token":                                "",
	"GET /.well-known/oauth-protected-resource/mcp":     "",
	"GET /.well-known/oauth-authorization-server/oauth": "",

	"GET /me": auth.RoleDemo,

	"GET /v1/documents":         auth.RoleDemo,
	"POST /v1/documents":        auth.RoleMember,
	"DELETE /v1/documents/{id}": auth.RoleAdmin,
	"POST /v1/search":           auth.RoleDemo,
	"POST /v1/search/debug":     auth.RoleDemo,
	"POST /v1/answer":           auth.RoleDemo,

	"GET /v1/documents/deletions":      auth.RoleDemo,
	"GET /v1/documents/{id}":           auth.RoleDemo,
	"GET /v1/documents/{id}/passages":  auth.RoleDemo,
	"POST /v1/documents/{id}/reingest": auth.RoleMember,
	"PATCH /v1/documents/{id}/acl":     auth.RoleAdmin,
	"GET /v1/workspace/sample":         auth.RoleDemo,
	"POST /v1/workspace/sample":        auth.RoleMember,
	"POST /v1/settings/model-key/test": auth.RoleAdmin,

	"GET /v1/settings/model-key":    auth.RoleDemo,
	"PUT /v1/settings/model-key":    auth.RoleAdmin,
	"DELETE /v1/settings/model-key": auth.RoleAdmin,
	// Embeddings settings (W5, ADR-009).
	"GET /v1/settings/embeddings":        auth.RoleDemo,
	"PUT /v1/settings/embeddings":        auth.RoleAdmin,
	"DELETE /v1/settings/embeddings/key": auth.RoleAdmin,

	"GET /v1/agents":              auth.RoleDemo,
	"POST /v1/agents":             auth.RoleAdmin,
	"POST /v1/agents/{id}/revoke": auth.RoleAdmin,
	"GET /v1/tools":               auth.RoleDemo,
	"GET /v1/grants":              auth.RoleDemo,
	"POST /v1/grants":             auth.RoleAdmin,
	"DELETE /v1/grants":           auth.RoleAdmin,
	"GET /v1/audit":               auth.RoleDemo,

	// W2: presets, agent lifecycle, MCP keys, test connection, sample data.
	"GET /v1/presets":                               auth.RoleDemo,
	"PATCH /v1/agents/{id}":                         auth.RoleAdmin,
	"POST /v1/agents/{id}/rotate-secret":            auth.RoleAdmin,
	"PUT /v1/agents/{id}/grants":                    auth.RoleAdmin,
	"POST /v1/grants/batch":                         auth.RoleAdmin,
	"GET /v1/agents/{id}/connect":                   auth.RoleDemo,
	"POST /v1/agents/{id}/test":                     auth.RoleAdmin,
	"GET /v1/agents/{id}/mcp-keys":                  auth.RoleDemo,
	"POST /v1/agents/{id}/mcp-keys":                 auth.RoleAdmin,
	"POST /v1/agents/{id}/mcp-keys/{key_id}/revoke": auth.RoleAdmin,
	"GET /v1/sample-directory":                      auth.RoleDemo,
	"POST /v1/sample-directory":                     auth.RoleAdmin,
	"DELETE /v1/sample-directory":                   auth.RoleAdmin,

	"GET /v1/approvals":               auth.RoleDemo,
	"GET /v1/approvals/{id}":          auth.RoleDemo,
	"POST /v1/approvals/{id}/approve": auth.RoleAdmin,
	"POST /v1/approvals/{id}/reject":  auth.RoleAdmin,

	"GET /v1/workspace/overview":             auth.RoleDemo,
	"GET /v1/workspace/usage":                auth.RoleDemo,
	"GET /v1/workspace/settings":             auth.RoleDemo,
	"PUT /v1/workspace/settings":             auth.RoleAdmin,
	"DELETE /v1/workspace":                   auth.RoleOwner,
	"GET /v1/settings/api-keys":              auth.RoleAdmin,
	"POST /v1/settings/api-keys":             auth.RoleAdmin,
	"POST /v1/settings/api-keys/{id}/revoke": auth.RoleAdmin,

	// Oversight (W3, routes_oversight.go).
	"GET /v1/approvals/count":                        auth.RoleDemo,
	"POST /v1/approvals/reject":                      auth.RoleAdmin,
	"POST /v1/approvals/{id}/rerequest":              auth.RoleAdmin,
	"GET /v1/policies":                               auth.RoleDemo,
	"PUT /v1/policies":                               auth.RoleAdmin,
	"DELETE /v1/policies/{id}":                       auth.RoleAdmin,
	"GET /v1/settings/notifications":                 auth.RoleDemo,
	"POST /v1/settings/notifications":                auth.RoleAdmin,
	"PUT /v1/settings/notifications/{id}":            auth.RoleAdmin,
	"DELETE /v1/settings/notifications/{id}":         auth.RoleAdmin,
	"POST /v1/settings/notifications/{id}/test":      auth.RoleAdmin,
	"GET /v1/settings/notifications/{id}/deliveries": auth.RoleDemo,
	"GET /v1/audit/admin":                            auth.RoleDemo,
	"GET /v1/audit/export":                           auth.RoleMember,
	"GET /v1/settings/retention":                     auth.RoleDemo,
	"PUT /v1/settings/retention":                     auth.RoleOwner,

	// Config as code (Phase 10, routes_config.go): plan and export read,
	// apply and "stop managing" change agents and policies.
	"GET /v1/agents/{id}":              auth.RoleDemo,
	"POST /v1/config/plan":             auth.RoleDemo,
	"POST /v1/config/apply":            auth.RoleAdmin,
	"GET /v1/config/export":            auth.RoleDemo,
	"DELETE /v1/agents/{id}/managed":   auth.RoleAdmin,
	"DELETE /v1/policies/{id}/managed": auth.RoleAdmin,

	// MCP servers (Phase 11, routes_upstreams.go).
	"GET /v1/upstreams":                   auth.RoleDemo,
	"POST /v1/upstreams":                  auth.RoleAdmin,
	"POST /v1/runners":                    auth.RoleAdmin,
	"POST /v1/slack/install":              auth.RoleAdmin,
	"POST /v1/slack/install/complete":     auth.RoleAdmin,
	"GET /v1/slack/link/{code}":           auth.RoleMember,
	"POST /v1/slack/link/{code}":          auth.RoleMember,
	"GET /v1/cli/logins/{code}":           auth.RoleAdmin,
	"POST /v1/cli/logins/{code}/approve":  auth.RoleAdmin,
	"POST /v1/cli/logins/{code}/deny":     auth.RoleAdmin,
	"POST /v1/upstreams/{id}/oauth/start": auth.RoleAdmin,
	"POST /v1/upstreams/oauth/complete":   auth.RoleAdmin,
	"GET /v1/upstreams/{id}":              auth.RoleDemo,
	"PATCH /v1/upstreams/{id}":            auth.RoleAdmin,
	"DELETE /v1/upstreams/{id}":           auth.RoleAdmin,
	"POST /v1/upstreams/{id}/sync":        auth.RoleAdmin,
	"POST /v1/upstreams/{id}/review":      auth.RoleAdmin,
	"DELETE /v1/upstreams/{id}/managed":   auth.RoleAdmin,
}

// The table is read from the mux the gateway really builds, not from a list
// kept by hand next to it.
func TestRouteRoleTable(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	key, _ := jwk.Import(pub)
	set := jwk.NewSet()
	_ = set.AddKey(key)
	verifier := auth.NewHumanVerifier(auth.StaticKeySet{Set: set}, "iss", "conduit-api", "tenant")
	api := server.New(nil, verifier, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	api.Handler()

	seen := map[string]bool{}
	for _, r := range api.Routes() {
		if seen[r.Pattern] {
			t.Errorf("%s registered twice", r.Pattern)
		}
		seen[r.Pattern] = true
		want, ok := wantRoles[r.Pattern]
		if !ok {
			t.Errorf("%s (least role %q) is not in wantRoles in roles_test.go: add it with the role from assumption A3", r.Pattern, r.MinRole)
			continue
		}
		if r.MinRole != want {
			t.Errorf("%s: least role %q, want %q", r.Pattern, r.MinRole, want)
		}
		if r.MinRole == "" && !strings.HasPrefix(r.Pattern, "POST /v1/cli/") &&
			r.Pattern != "POST /v1/slack/actions" && !strings.HasPrefix(r.Pattern, "POST /v1/runner/") &&
			(strings.Contains(r.Pattern, "/v1/") || strings.HasSuffix(r.Pattern, " /me")) {
			t.Errorf("%s is a human route registered as public", r.Pattern)
		}
	}
	for pattern := range wantRoles {
		if !seen[pattern] {
			t.Errorf("%s is in wantRoles but not registered", pattern)
		}
	}
}

func (e *env) tokenWith(tenant, subject string, claims map[string]any) string {
	now := time.Now()
	b := jwt.NewBuilder().Issuer(humanIssuer).Audience([]string{"conduit-api"}).Subject(subject).
		IssuedAt(now).Expiration(now.Add(5*time.Minute)).Claim("tenant", tenant)
	for k, v := range claims {
		b = b.Claim(k, v)
	}
	tok, _ := b.Build()
	key, _ := jwk.Import(e.human)
	_ = key.Set(jwk.KeyIDKey, "web")
	signed, err := jwt.Sign(tok, jwt.WithKey(jwa.EdDSA(), key))
	if err != nil {
		e.t.Fatal(err)
	}
	return string(signed)
}

// Every human route, called by every role: below the route's least role it is
// 403 FORBIDDEN_ROLE before the handler runs; at or above it the handler runs
// (whatever it then answers, it is not a role refusal).
func TestRouteRoleMatrix(t *testing.T) {
	e := newEnv(t, ratelimit.Limit{PerMinute: 1000, Burst: 1000})
	tokens := map[auth.Role]string{}
	for _, role := range auth.Roles {
		tokens[role] = e.roleToken(e.tenantA, string(role))
	}
	for _, rule := range e.api.Routes() {
		if rule.MinRole == "" {
			continue
		}
		method, path, _ := strings.Cut(rule.Pattern, " ")
		path = strings.ReplaceAll(path, "{id}", "00000000-0000-0000-0000-000000000000")
		for _, role := range auth.Roles {
			status, body := e.do(method, path, tokens[role], map[string]any{})
			refused := status == 403 && body["code"] == server.CodeForbiddenRole
			if role.AtLeast(rule.MinRole) {
				if refused {
					t.Errorf("%s as %s: refused, want allowed (%v)", rule.Pattern, role, body)
				}
				continue
			}
			if !refused || body["required_role"] != string(rule.MinRole) || body["role"] != string(role) {
				t.Errorf("%s as %s: got %d %v, want 403 FORBIDDEN_ROLE", rule.Pattern, role, status, body)
			}
		}
	}

	// The copy says what is missing.
	status, body := e.do("POST", "/v1/agents", tokens[auth.RoleMember], map[string]any{"name": "x"})
	if status != 403 || !strings.Contains(body["detail"].(string), "admin role") {
		t.Fatalf("member creating an agent: %d %v", status, body)
	}
	// A token from before roles existed is a member: it can read, and the
	// admin routes refuse it.
	legacy := e.tokenWith(e.tenantA, "user_old", nil)
	if status, body := e.do("GET", "/v1/agents", legacy, nil); status != 200 {
		t.Fatalf("legacy token read: %d %v", status, body)
	}
	if status, body := e.do("POST", "/v1/grants", legacy, map[string]any{}); status != 403 || body["role"] != "member" {
		t.Fatalf("legacy token write: %d %v", status, body)
	}
	// An unknown role is not a role: the token is refused outright.
	if status, _ := e.do("GET", "/v1/agents", e.roleToken(e.tenantA, "superuser"), nil); status != 401 {
		t.Fatalf("unknown role: %d", status)
	}
}

func TestMeCarriesWorkspaceClaims(t *testing.T) {
	e := newEnv(t, ratelimit.Limit{PerMinute: 1000, Burst: 1000})
	tok := e.tokenWith(e.tenantA, "user_ann", map[string]any{
		"role": "owner", "name": "Ann", "email": "ann@example.com", "groups": []string{"hr", "it"},
	})
	status, body := e.do("GET", "/me", tok, nil)
	groups, _ := body["groups"].([]any)
	if status != 200 || body["role"] != "owner" || body["name"] != "Ann" || body["email"] != "ann@example.com" ||
		len(groups) != 2 || groups[0] != "hr" || body["tenant"] != e.tenantA {
		t.Fatalf("/me: %d %v", status, body)
	}
	status, body = e.do("GET", "/me", e.tokenWith(e.tenantA, "user_old", nil), nil)
	if groups, ok := body["groups"].([]any); status != 200 || body["role"] != "member" || !ok || len(groups) != 0 || body["name"] != nil {
		t.Fatalf("/me for an old token: %d %v", status, body)
	}
}

// Contract K2 through the API: each agent and grant change writes one admin
// event, named after the person, in the change's own transaction; no-ops and
// refused attempts write none.
func TestAgentAndGrantChangesAreLogged(t *testing.T) {
	e := newEnv(t, ratelimit.Limit{PerMinute: 1000, Burst: 1000})
	admin := e.tokenWith(e.tenantA, "user_ada", map[string]any{"role": "admin", "name": "Ada Admin"})
	member := e.roleToken(e.tenantA, "member")

	status, body := e.do("POST", "/v1/agents", admin, map[string]string{"name": "logged-bot"})
	if status != 201 {
		t.Fatalf("create: %d %v", status, body)
	}
	agentID := body["agent"].(map[string]any)["id"].(string)
	grant := map[string]string{"agent_id": agentID, "tool": "search_documents"}
	for range 2 { // the second grant is a no-op
		if status, body := e.do("POST", "/v1/grants", admin, grant); status != 201 {
			t.Fatalf("grant: %d %v", status, body)
		}
	}
	if status, _ := e.do("POST", "/v1/grants", member, map[string]string{"agent_id": agentID, "tool": "get_passage"}); status != 403 {
		t.Fatalf("member grant: %d", status)
	}
	if status, body := e.do("DELETE", "/v1/grants?agent_id="+agentID+"&tool=search_documents", admin, nil); status != 204 {
		t.Fatalf("ungrant: %d %v", status, body)
	}
	for range 2 { // the second revoke is a no-op
		if status, body := e.do("POST", "/v1/agents/"+agentID+"/revoke", admin, nil); status != 200 {
			t.Fatalf("revoke: %d %v", status, body)
		}
	}

	events, err := adminlog.Recent(context.Background(), e.st.Pool(), e.tenantA, 50)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ev := range events {
		if ev.TargetID != agentID {
			continue
		}
		got = append(got, ev.Action)
		if ev.Actor != "user_ada" || ev.ActorName != "Ada Admin" || ev.TargetType != "agent" {
			t.Errorf("event %+v", ev)
		}
		if ev.Action == adminlog.GrantAdd && ev.Detail["tool"] != "search_documents" {
			t.Errorf("grant.add detail %v", ev.Detail)
		}
	}
	want := []string{"agent.revoke", "grant.remove", "grant.add", "agent.create"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("admin events %v, want %v", got, want)
	}
}
