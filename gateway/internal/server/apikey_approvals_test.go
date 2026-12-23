package server_test

// Admin API keys act for the person who made them: they can't approve that
// person's agents' held calls (nor calls of an agent the key made), and they
// lose what their creator loses when demoted or removed.

import (
	"context"
	"net/http"
	"testing"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/server"
)

func (e *env) apiKey(tenant, subject, scope string) (token, id string) {
	e.t.Helper()
	human := e.tokenWith(tenant, subject, map[string]any{"role": "admin", "admins": 2})
	status, body := e.do("POST", "/v1/settings/api-keys", human, map[string]any{"name": "ci-" + subject, "scope": scope})
	if status != http.StatusCreated {
		e.t.Fatalf("create key for %s: %d %v", subject, status, body)
	}
	return body["key"].(string), body["api_key"].(map[string]any)["id"].(string)
}

func TestAPIKeysCantApproveTheirCreatorsAgents(t *testing.T) {
	e := newEnv(t, generous)
	ctx := context.Background()
	// createAgent signs as user_it: that person created the agent.
	agent := e.createAgent(e.tenantA, resetTool)
	cs := e.session(e.agentToken(agent))
	itKey, itKeyID := e.apiKey(e.tenantA, "user_it", "admin")
	otherKey, _ := e.apiKey(e.tenantA, "user_other", "admin")

	var hash string
	if err := e.st.Pool().QueryRow(ctx, `SELECT secret_hash FROM admin_api_keys WHERE id = $1`, itKeyID).Scan(&hash); err != nil || len(hash) < 9 || hash[:8] != "$sha256$" {
		t.Fatalf("stored hash %q, %v: want the sha256 form", hash, err)
	}

	// The creator's own key can't approve; it can still reject.
	id := hold(t, cs, e.emailA, "key-1")
	status, body := e.do("POST", "/v1/approvals/"+id+"/approve", itKey, map[string]any{})
	if status != http.StatusConflict || body["code"] != server.CodeSelfApproval {
		t.Fatalf("creator's key approves: %d %v", status, body)
	}
	if n := e.resetCount(e.tenantA, e.emailA); n != 0 {
		t.Fatalf("refused approval ran the tool: %d", n)
	}
	// Someone else's key can.
	if status, body := e.do("POST", "/v1/approvals/"+id+"/approve", otherKey, map[string]any{}); status != 200 {
		t.Fatalf("another person's key approves: %d %v", status, body)
	}
	id = hold(t, cs, e.emailA, "key-2")
	if status, body := e.do("POST", "/v1/approvals/"+id+"/reject", itKey, map[string]any{}); status != 200 {
		t.Fatalf("creator's key rejects: %d %v", status, body)
	}

	// An agent the key made counts as the key creator's: neither that key nor
	// its creator can approve its calls, so a person always decides.
	status, body = e.do("POST", "/v1/agents", itKey, map[string]string{"name": "made-by-key"})
	if status != http.StatusCreated {
		t.Fatalf("key creates agent: %d %v", status, body)
	}
	made := agentCreds{
		id: body["agent"].(map[string]any)["id"].(string), clientID: body["agent"].(map[string]any)["client_id"].(string),
		secret: body["client_secret"].(string), tenant: e.tenantA,
	}
	if status, body := e.do("POST", "/v1/grants", itKey, map[string]string{"agent_id": made.id, "tool": resetTool}); status != http.StatusCreated {
		t.Fatalf("key grants: %d %v", status, body)
	}
	cs2 := e.session(e.agentToken(made))
	id = hold(t, cs2, e.emailA, "key-3")
	status, body = e.do("GET", "/v1/approvals/"+id, e.humanToken(e.tenantA, "conduit-api"), nil)
	if status != 200 || body["approval"].(map[string]any)["agent_created_by"] != "user_it" {
		t.Fatalf("agent_created_by for a key's agent: %d %v", status, body)
	}
	if status, body := e.do("POST", "/v1/approvals/"+id+"/approve", itKey, map[string]any{}); status != http.StatusConflict || body["code"] != server.CodeSelfApproval {
		t.Fatalf("the key approves its own agent's call: %d %v", status, body)
	}
	creator := e.tokenWith(e.tenantA, "user_it", map[string]any{"role": "admin", "admins": 2})
	if status, body := e.do("POST", "/v1/approvals/"+id+"/approve", creator, map[string]any{}); status != http.StatusConflict || body["code"] != server.CodeSelfApproval {
		t.Fatalf("the key's creator approves the key's agent's call: %d %v", status, body)
	}
	other := e.tokenWith(e.tenantA, "user_other", map[string]any{"role": "admin", "admins": 2})
	if status, body := e.do("POST", "/v1/approvals/"+id+"/approve", other, map[string]any{}); status != 200 {
		t.Fatalf("another admin approves: %d %v", status, body)
	}

	// The workspace setting relaxes it for keys too.
	if status, _ := e.do("PUT", "/v1/workspace/settings", e.humanToken(e.tenantA, "conduit-api"), map[string]any{"allow_self_approval": true}); status != 200 {
		t.Fatalf("relax: %d", status)
	}
	id = hold(t, cs, e.emailA, "key-4")
	if status, body := e.do("POST", "/v1/approvals/"+id+"/approve", itKey, map[string]any{}); status != 200 {
		t.Fatalf("relaxed: creator's key approves: %d %v", status, body)
	}
}

func TestAPIKeysFollowTheirCreatorsMembership(t *testing.T) {
	e := newEnv(t, generous)
	ctx := context.Background()
	pool := e.st.Pool()
	var ready bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.member') IS NOT NULL AND to_regclass('public.organization') IS NOT NULL`).Scan(&ready); err != nil || !ready {
		t.Skip("Better Auth's tables are missing (run pnpm auth:migrate): skipping")
	}
	user := "user_keys_" + e.tenantA
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO organization (id, name, slug, "createdAt") VALUES ($1, $1, $1, now())`, e.tenantA)
	exec(`INSERT INTO "user" (id, name, email, "emailVerified") VALUES ($1, 'Kay', $1 || '@example.test', true)`, user)
	exec(`INSERT INTO member (id, "organizationId", "userId", role, "createdAt") VALUES ($1, $2, $1, 'admin', now())`, user, e.tenantA)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM member WHERE "userId" = $1`, user)
		_, _ = pool.Exec(context.Background(), `DELETE FROM "user" WHERE id = $1`, user)
		_, _ = pool.Exec(context.Background(), `DELETE FROM organization WHERE id = $1`, e.tenantA)
	})
	key, _ := e.apiKey(e.tenantA, user, "admin")

	if status, body := e.do("POST", "/v1/agents", key, map[string]string{"name": "while-admin"}); status != http.StatusCreated {
		t.Fatalf("admin's key creates an agent: %d %v", status, body)
	}
	// Demoted to member: the admin key acts as a member from the next request.
	exec(`UPDATE member SET role = 'member' WHERE "userId" = $1`, user)
	if status, body := e.do("POST", "/v1/agents", key, map[string]string{"name": "after-demotion"}); status != http.StatusForbidden {
		t.Fatalf("demoted admin's key creates an agent: %d %v", status, body)
	}
	if status, _ := e.do("GET", "/v1/agents", key, nil); status != 200 {
		t.Fatalf("demoted admin's key reads: %d", status)
	}
	// Removed from the workspace: the key stops working.
	exec(`DELETE FROM member WHERE "userId" = $1`, user)
	if status, _ := e.do("GET", "/v1/agents", key, nil); status != http.StatusUnauthorized {
		t.Fatalf("removed member's key: %d", status)
	}
	// Keys from tools that are not people (mint-dev-token) are unaffected.
	if status, _ := e.do("GET", "/v1/agents", e.mintedKey(e.tenantA), nil); status != 200 {
		t.Fatalf("minted key: %d", status)
	}
}

// mintedKey makes a read key the way mint-dev-token does: its creator is a
// tool, not a person.
func (e *env) mintedKey(tenant string) string {
	e.t.Helper()
	id, err := auth.NewAPIKeyID()
	if err != nil {
		e.t.Fatal(err)
	}
	token, secret, last4, err := auth.NewAPIKey(id)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.CreateAPIKey(context.Background(), tenant, id, "minted", "read", auth.HashAPIKeySecret(secret), last4, nil,
		adminlog.Actor{ID: "mint-dev-token", Name: "mint-dev-token (local dev)"}); err != nil {
		e.t.Fatal(err)
	}
	return token
}

// The inbox says up front which calls the viewer can't approve, by the same
// rule the approve guard applies.
func TestInboxMarksCallsTheViewerCantApprove(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, resetTool)
	cs := e.session(e.agentToken(agent))
	id := hold(t, cs, e.emailA, "mark-1")
	blocked := func(token string) any {
		t.Helper()
		status, body := e.do("GET", "/v1/approvals/"+id, token, nil)
		if status != 200 {
			t.Fatalf("get: %d %v", status, body)
		}
		one := body["approval"].(map[string]any)["self_approval_blocked"]
		_, list := e.do("GET", "/v1/approvals?status=pending", token, nil)
		for _, raw := range list["approvals"].([]any) {
			if c := raw.(map[string]any); c["call_id"] == id && c["self_approval_blocked"] != one {
				t.Fatalf("list and get disagree: %v vs %v", c["self_approval_blocked"], one)
			}
		}
		return one
	}
	creator := func(admins int) string {
		return e.tokenWith(e.tenantA, "user_it", map[string]any{"role": "admin", "admins": admins})
	}
	if got := blocked(creator(2)); got != true {
		t.Fatalf("creator with another admin: %v", got)
	}
	if got := blocked(creator(1)); got != false {
		t.Fatalf("sole admin: %v", got)
	}
	if got := blocked(e.tokenWith(e.tenantA, "user_other", map[string]any{"role": "admin", "admins": 2})); got != false {
		t.Fatalf("another admin: %v", got)
	}
	if status, _ := e.do("PUT", "/v1/workspace/settings", e.humanToken(e.tenantA, "conduit-api"), map[string]any{"allow_self_approval": true}); status != 200 {
		t.Fatal("relax")
	}
	if got := blocked(creator(2)); got != false {
		t.Fatalf("self-approval allowed: %v", got)
	}
}
