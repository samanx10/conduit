package server_test

// The workspace itself (Phase 8 W1 items 5-7) against real Postgres: the
// Overview counts, usage, the self-approval guard, deleting a workspace, and
// admin API keys as a third kind of caller.

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/server"
)

func TestOverviewCountsFromData(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.humanToken(e.tenantA, "conduit-api")

	status, body := e.do("GET", "/v1/workspace/overview", admin, nil)
	if status != 200 {
		t.Fatalf("overview: %d %v", status, body)
	}
	docs := body["documents"].(map[string]any)
	if docs["total"] != 1.0 || docs["ready"] != 1.0 || body["grants"] != 0.0 || body["first_call_at"] != nil ||
		body["first_decision_at"] != nil || len(body["recent"].([]any)) != 0 {
		t.Fatalf("empty workspace: %v", body)
	}

	agent := e.createAgent(e.tenantA, "search_documents", resetTool)
	cs := e.session(e.agentToken(agent))
	if code, _ := callTool(t, cs, "search_documents", map[string]any{"query": "refund"}, "ov-1"); code != "ALLOWED" {
		t.Fatalf("search: %s", code)
	}
	id := hold(t, cs, e.emailA, "ov-2")
	if status, body := e.decide(e.tenantA, id, "reject", map[string]string{"reason": "no"}); status != 200 {
		t.Fatalf("reject: %d %v", status, body)
	}

	_, body = e.do("GET", "/v1/workspace/overview", admin, nil)
	agents := body["agents"].(map[string]any)
	calls := body["calls_24h"].(map[string]any)
	recent := body["recent"].([]any)
	if agents["active"] != 1.0 || agents["called_24h"] != 1.0 || body["grants"] != 2.0 ||
		calls["ALLOWED"] != 1.0 || calls["PENDING_APPROVAL"] != 1.0 || calls["REJECTED"] != 1.0 ||
		body["first_call_at"] == nil || body["first_decision_at"] == nil || body["pending_approvals"] != 0.0 || len(recent) != 3 {
		t.Fatalf("overview after calls: %v", body)
	}
	if first := recent[0].(map[string]any); first["decision"] != "REJECTED" || first["agent_name"] != "it-bot" {
		t.Fatalf("latest row first: %v", first)
	}
	// Another workspace sees none of it.
	_, other := e.do("GET", "/v1/workspace/overview", e.humanToken(e.tenantB, "conduit-api"), nil)
	if other["agents"].(map[string]any)["active"] != 0.0 || len(other["recent"].([]any)) != 0 {
		t.Fatalf("tenant B sees A: %v", other)
	}
}

func TestUsageAgainstCaps(t *testing.T) {
	e := newEnv(t, generous)
	e.createAgent(e.tenantA)
	status, body := e.do("GET", "/v1/workspace/usage", e.roleToken(e.tenantA, "member"), nil)
	if status != 200 {
		t.Fatalf("usage: %d %v", status, body)
	}
	if body["documents"].(map[string]any)["used"] != 1.0 || body["agents"].(map[string]any)["used"] != 1.0 ||
		body["agents"].(map[string]any)["cap"] != nil {
		t.Fatalf("usage: %v", body)
	}
}

func TestSelfApprovalGuard(t *testing.T) {
	e := newEnv(t, generous)
	// createAgent signs as user_it: that person created the agent.
	agent := e.createAgent(e.tenantA, resetTool)
	cs := e.session(e.agentToken(agent))
	creator := func(admins int) string {
		return e.tokenWith(e.tenantA, "user_it", map[string]any{"role": "admin", "admins": admins})
	}

	// With another admin around, the creator can't approve, but can reject.
	id := hold(t, cs, e.emailA, "self-1")
	status, body := e.do("POST", "/v1/approvals/"+id+"/approve", creator(2), map[string]any{})
	if status != http.StatusConflict || body["code"] != server.CodeSelfApproval {
		t.Fatalf("creator approve with 2 admins: %d %v", status, body)
	}
	if n := e.resetCount(e.tenantA, e.emailA); n != 0 {
		t.Fatalf("refused approval ran the tool: %d", n)
	}
	// Another admin can.
	other := e.tokenWith(e.tenantA, "user_other", map[string]any{"role": "admin", "admins": 2})
	if status, body := e.do("POST", "/v1/approvals/"+id+"/approve", other, map[string]any{}); status != 200 {
		t.Fatalf("other admin approve: %d %v", status, body)
	}

	// The only admin may approve their own agent's call.
	id = hold(t, cs, e.emailA, "self-2")
	if status, body := e.do("POST", "/v1/approvals/"+id+"/approve", creator(1), map[string]any{}); status != 200 {
		t.Fatalf("sole admin approve: %d %v", status, body)
	}

	// Rejecting your own agent's call is always allowed.
	id = hold(t, cs, e.emailA, "self-3")
	if status, body := e.do("POST", "/v1/approvals/"+id+"/reject", creator(3), map[string]any{}); status != 200 {
		t.Fatalf("creator reject: %d %v", status, body)
	}

	// The workspace setting relaxes it, and the change is logged.
	admin := e.humanToken(e.tenantA, "conduit-api")
	if status, body := e.do("PUT", "/v1/workspace/settings", e.roleToken(e.tenantA, "member"), map[string]any{"allow_self_approval": true}); status != 403 {
		t.Fatalf("member relaxes: %d %v", status, body)
	}
	status, body = e.do("PUT", "/v1/workspace/settings", admin, map[string]any{"allow_self_approval": true})
	if status != 200 || body["settings"].(map[string]any)["allow_self_approval"] != true {
		t.Fatalf("relax: %d %v", status, body)
	}
	id = hold(t, cs, e.emailA, "self-4")
	if status, body := e.do("POST", "/v1/approvals/"+id+"/approve", creator(2), map[string]any{}); status != 200 {
		t.Fatalf("relaxed approve: %d %v", status, body)
	}
	if status, _ := e.do("PUT", "/v1/workspace/settings", admin, map[string]any{"nope": 1}); status != 400 {
		t.Fatalf("bad body: %d", status)
	}
	events, _ := adminlog.Recent(context.Background(), e.st.Pool(), e.tenantA, 50)
	found := false
	for _, ev := range events {
		if ev.Action == adminlog.WorkspaceSelfApproval && ev.Detail["allow_self_approval"] == true {
			found = true
		}
	}
	if !found {
		t.Fatal("no workspace.self_approval event")
	}
}

func TestDeleteWorkspaceClosesIt(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, "search_documents")
	owner := e.roleToken(e.tenantA, "owner")

	if status, _ := e.do("DELETE", "/v1/workspace", e.humanToken(e.tenantA, "conduit-api"), map[string]string{"confirm": e.tenantA}); status != 403 {
		t.Fatalf("admin delete: %d", status)
	}
	if status, _ := e.do("DELETE", "/v1/workspace", owner, map[string]string{"confirm": "wrong"}); status != 400 {
		t.Fatalf("unconfirmed delete: %d", status)
	}
	status, body := e.do("DELETE", "/v1/workspace", owner, map[string]string{"confirm": e.tenantA})
	if status != 200 {
		t.Fatalf("delete: %d %v", status, body)
	}
	closed := body["closed"].(map[string]any)
	if closed["agents_revoked"] != 1.0 || closed["documents_deleted"] != 1.0 {
		t.Fatalf("closed: %v", closed)
	}

	// Every human route is now refused, for every role.
	for _, tok := range []string{owner, e.roleToken(e.tenantA, "member"), e.roleToken(e.tenantA, "demo")} {
		status, body := e.do("GET", "/v1/documents", tok, nil)
		if status != 403 || body["code"] != server.CodeWorkspaceClosed {
			t.Fatalf("closed workspace read: %d %v", status, body)
		}
	}
	// The agent can't get a token any more.
	form := strings.NewReader("grant_type=client_credentials&client_id=" + agent.clientID + "&client_secret=" + agent.secret)
	resp, err := http.Post(e.url+"/oauth/token", "application/x-www-form-urlencoded", form)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("revoked agent token: %d", resp.StatusCode)
	}

	ctx := context.Background()
	var docs, traces, outbox int
	if err := e.st.Pool().QueryRow(ctx, `SELECT
		(SELECT count(*) FROM documents WHERE tenant_id = $1),
		(SELECT count(*) FROM document_deletions WHERE tenant_id = $1),
		(SELECT count(*) FROM storage_deletions WHERE tenant_id = $1)`, e.tenantA).Scan(&docs, &traces, &outbox); err != nil {
		t.Fatal(err)
	}
	if docs != 0 || traces != 1 || outbox != 1 {
		t.Fatalf("documents %d, traces %d, outbox %d", docs, traces, outbox)
	}
	events, _ := adminlog.Recent(ctx, e.st.Pool(), e.tenantA, 5)
	if len(events) == 0 || events[0].Action != adminlog.WorkspaceDelete {
		t.Fatalf("admin events %v", events)
	}
	// Tenant B is untouched.
	if status, _ := e.do("GET", "/v1/documents", e.humanToken(e.tenantB, "conduit-api"), nil); status != 200 {
		t.Fatalf("tenant B: %d", status)
	}
	t.Cleanup(func() {
		_, _ = e.st.Pool().Exec(context.Background(), `DELETE FROM storage_deletions WHERE tenant_id = $1`, e.tenantA)
	})
}

func TestAdminAPIKeys(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.tokenWith(e.tenantA, "user_ada", map[string]any{"role": "admin", "name": "Ada"})

	if status, _ := e.do("POST", "/v1/settings/api-keys", e.roleToken(e.tenantA, "member"), map[string]string{"name": "ci", "scope": "read"}); status != 403 {
		t.Fatalf("member creates key: %d", status)
	}
	if status, _ := e.do("POST", "/v1/settings/api-keys", admin, map[string]string{"name": "ci", "scope": "root"}); status != 400 {
		t.Fatalf("bad scope: %d", status)
	}
	keys := map[string]string{}
	ids := map[string]string{}
	for _, scope := range []string{"read", "write", "admin"} {
		status, body := e.do("POST", "/v1/settings/api-keys", admin, map[string]any{"name": "ci-" + scope, "scope": scope, "expires_in_days": 30})
		if status != 201 {
			t.Fatalf("create %s: %d %v", scope, status, body)
		}
		k := body["api_key"].(map[string]any)
		if _, leaked := k["secret_hash"]; leaked || k["scope"] != scope || k["expires_at"] == nil {
			t.Fatalf("listed key %v", k)
		}
		keys[scope] = body["key"].(string)
		ids[scope] = k["id"].(string)
	}

	// Scope is role: read can read only, write can upload-level writes,
	// admin can manage agents. None can manage keys or act as the owner.
	if status, body := e.do("GET", "/v1/agents", keys["read"], nil); status != 200 {
		t.Fatalf("read key reads: %d %v", status, body)
	}
	if status, body := e.do("POST", "/v1/agents", keys["read"], map[string]string{"name": "x"}); status != 403 || !strings.Contains(body["detail"].(string), "scope") {
		t.Fatalf("read key writes: %d %v", status, body)
	}
	if status, _ := e.do("POST", "/v1/agents", keys["write"], map[string]string{"name": "x"}); status != 403 {
		t.Fatalf("write key creates agent: %d", status)
	}
	status, body := e.do("POST", "/v1/agents", keys["admin"], map[string]string{"name": "made-by-key"})
	if status != 201 {
		t.Fatalf("admin key creates agent: %d %v", status, body)
	}
	if status, _ := e.do("GET", "/v1/settings/api-keys", keys["admin"], nil); status != 403 {
		t.Fatalf("key lists keys: %d", status)
	}
	if status, _ := e.do("DELETE", "/v1/workspace", keys["admin"], map[string]string{"confirm": e.tenantA}); status != 403 {
		t.Fatalf("key deletes workspace: %d", status)
	}
	status, me := e.do("GET", "/me", keys["admin"], nil)
	if status != 200 || me["kind"] != "apikey" || me["sub"] != "apikey:"+ids["admin"] || me["tenant"] != e.tenantA {
		t.Fatalf("/me as key: %d %v", status, me)
	}
	// The agent it made names the key as its creator in the admin log.
	events, _ := adminlog.Recent(context.Background(), e.st.Pool(), e.tenantA, 10)
	if events[0].Action != adminlog.AgentCreate || events[0].Actor != "apikey:"+ids["admin"] || events[0].ActorName != "ci-admin" {
		t.Fatalf("agent.create by key: %+v", events[0])
	}

	// Never on /mcp: that endpoint takes agent tokens only.
	req, _ := http.NewRequest("POST", e.url+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Authorization", "Bearer "+keys["admin"])
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("key on /mcp: %d", resp.StatusCode)
	}

	// Last used is recorded; revoking stops the key at once.
	var used bool
	if err := e.st.Pool().QueryRow(context.Background(), `SELECT last_used_at IS NOT NULL FROM admin_api_keys WHERE id = $1`, ids["read"]).Scan(&used); err != nil || !used {
		t.Fatalf("last_used_at: %v %v", used, err)
	}
	if status, body := e.do("POST", "/v1/settings/api-keys/"+ids["read"]+"/revoke", admin, nil); status != 200 || body["api_key"].(map[string]any)["revoked_at"] == nil {
		t.Fatalf("revoke: %d %v", status, body)
	}
	if status, _ := e.do("GET", "/v1/agents", keys["read"], nil); status != 401 {
		t.Fatalf("revoked key: %d", status)
	}
	if status, _ := e.do("POST", "/v1/settings/api-keys/"+ids["read"]+"/revoke", e.humanToken(e.tenantB, "conduit-api"), nil); status != 404 {
		t.Fatalf("other tenant revokes: %d", status)
	}
	status, body = e.do("GET", "/v1/settings/api-keys", admin, nil)
	if list := body["api_keys"].([]any); status != 200 || len(list) != 3 || list[2].(map[string]any)["revoked_at"] == nil {
		t.Fatalf("list: %d %v", status, body)
	}
	// A tampered key is refused.
	bad := keys["write"][:len(keys["write"])-1] + "A"
	if bad == keys["write"] {
		bad = keys["write"][:len(keys["write"])-1] + "B"
	}
	if status, _ := e.do("GET", "/v1/agents", bad, nil); status != 401 {
		t.Fatalf("tampered key: %d", status)
	}
}
