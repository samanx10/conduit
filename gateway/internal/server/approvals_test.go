package server_test

// Held calls end to end: the risk gate, the human inbox, exactly-once
// decisions and the agent's polling tool, against real Postgres and a real
// MCP client. Skipped without DATABASE_URL, like the rest of this package.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
)

const resetTool = "reset_password"

func (e *env) resetCount(tenant, email string) int {
	e.t.Helper()
	var n int
	if err := e.st.Pool().QueryRow(context.Background(),
		`SELECT reset_count FROM mock_accounts WHERE tenant_id = $1 AND email = $2`, tenant, email).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) pendingRows(tenant, agentID string) int {
	e.t.Helper()
	var n int
	if err := e.st.Pool().QueryRow(context.Background(),
		`SELECT count(*) FROM tool_calls WHERE tenant_id = $1 AND agent_id::text = $2 AND status = 'pending'`,
		tenant, agentID).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// hold makes a reset_password call and returns its call_id.
func hold(t *testing.T, cs *sdk.ClientSession, email, trace string) string {
	t.Helper()
	code, payload := callTool(t, cs, resetTool, map[string]any{"email": email, "reason": "locked out"}, trace)
	if code != "PENDING_APPROVAL" {
		t.Fatalf("reset_password: %s %v", code, payload)
	}
	id, _ := payload["call_id"].(string)
	if id == "" || payload["status"] != "pending" || payload["expires_at"] == nil {
		t.Fatalf("held call payload %v", payload)
	}
	return id
}

func (e *env) decide(tenant, id, verb string, body any) (int, map[string]any) {
	return e.do("POST", "/v1/approvals/"+id+"/"+verb, e.humanToken(tenant, "conduit-api"), body)
}

func approval(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	a, ok := body["approval"].(map[string]any)
	if !ok {
		t.Fatalf("no approval in %v", body)
	}
	return a
}

func TestRiskGateHoldsHighRiskOnly(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, "search_documents", resetTool)
	cs := e.session(e.agentToken(agent))

	if code, _ := callTool(t, cs, "search_documents", map[string]any{"query": "refund"}, ""); code != "ALLOWED" {
		t.Fatalf("low-risk call: %s", code)
	}
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{
		Name: resetTool, Arguments: map[string]any{"email": e.emailA, "reason": "locked out"}, Meta: sdk.Meta{"trace_id": "held-1"},
	})
	if err != nil || !res.IsError {
		t.Fatalf("held call must be a tool error: %v %+v", err, res)
	}
	var payload map[string]any
	_ = json.Unmarshal([]byte(res.Content[0].(*sdk.TextContent).Text), &payload)
	if payload["code"] != "PENDING_APPROVAL" || payload["call_id"] == nil || res.Meta["conduit/call_id"] != payload["call_id"] {
		t.Fatalf("payload %v meta %v", payload, res.Meta)
	}
	if n := e.resetCount(e.tenantA, e.emailA); n != 0 {
		t.Fatalf("held call executed: reset_count=%d", n)
	}
	rows := e.auditRows(e.tenantA, "trace_id=held-1")
	if len(rows) != 1 || rows[0]["decision"] != "PENDING_APPROVAL" || rows[0]["stage"] != "risk" || rows[0]["call_id"] != payload["call_id"] {
		t.Fatalf("audit %v", rows)
	}
	status, body := e.do("GET", "/v1/approvals/"+payload["call_id"].(string), e.humanToken(e.tenantA, "conduit-api"), nil)
	a := approval(t, body)
	if status != 200 || a["status"] != "pending" || a["tool"] != resetTool || a["trace_id"] != "held-1" ||
		a["requested_audit_id"] != rows[0]["id"] || a["args"].(map[string]any)["email"] != e.emailA {
		t.Fatalf("approval %d %v", status, a)
	}
}

func TestIdenticalResendIsIdempotent(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, resetTool)
	cs := e.session(e.agentToken(agent))

	first := hold(t, cs, e.emailA, "")
	// Same arguments in another key order: the same call.
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{
		Name: resetTool, Arguments: json.RawMessage(`{"reason":"locked out","email":"` + e.emailA + `"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var again map[string]any
	_ = json.Unmarshal([]byte(res.Content[0].(*sdk.TextContent).Text), &again)
	if again["call_id"] != first {
		t.Fatalf("re-send got %v, want %s", again["call_id"], first)
	}
	if n := e.pendingRows(e.tenantA, agent.id); n != 1 {
		t.Fatalf("%d pending rows after an identical re-send", n)
	}
	// Different arguments are a different call.
	other, _ := callTool(t, cs, resetTool, map[string]any{"email": e.emailA, "reason": "other reason"}, "")
	if other != "PENDING_APPROVAL" || e.pendingRows(e.tenantA, agent.id) != 2 {
		t.Fatalf("different args: %s, %d pending", other, e.pendingRows(e.tenantA, agent.id))
	}
	// Another agent's identical call is its own.
	agent2 := e.createAgent(e.tenantA, resetTool)
	if id := hold(t, e.session(e.agentToken(agent2)), e.emailA, ""); id == first {
		t.Fatal("two agents share a held call")
	}
}

func TestApproveExecutesOnceWithStoredArgs(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, resetTool)
	cs := e.session(e.agentToken(agent))
	other := "zed@" + e.tenantA + ".example"
	if _, err := e.st.Pool().Exec(context.Background(), `INSERT INTO mock_accounts (tenant_id, email) VALUES ($1, $2)`, e.tenantA, other); err != nil {
		t.Fatal(err)
	}
	id := hold(t, cs, e.emailA, "trace-approve")

	// The approver can't change what runs: only a reason is read from the body.
	status, body := e.decide(e.tenantA, id, "approve", map[string]any{"reason": "verified by phone", "email": other, "args": map[string]any{"email": other}})
	a := approval(t, body)
	if status != 200 || a["status"] != "approved" || a["decided_by"] != "user_it" || a["executed_at"] == nil || a["error"] != nil {
		t.Fatalf("approve: %d %v", status, a)
	}
	if res := a["result"].(map[string]any); res["email"] != e.emailA || res["status"] != "reset_link_sent" {
		t.Fatalf("result %v", res)
	}
	if e.resetCount(e.tenantA, e.emailA) != 1 || e.resetCount(e.tenantA, other) != 0 {
		t.Fatalf("counts: stored %d, other %d", e.resetCount(e.tenantA, e.emailA), e.resetCount(e.tenantA, other))
	}
	// A second approval (or a rejection) changes nothing.
	for _, verb := range []string{"approve", "reject"} {
		if status, body := e.decide(e.tenantA, id, verb, nil); status != http.StatusConflict || approval(t, body)["status"] != "approved" {
			t.Fatalf("second %s: %d %v", verb, status, body)
		}
	}
	if n := e.resetCount(e.tenantA, e.emailA); n != 1 {
		t.Fatalf("executed %d times", n)
	}
	// The agent polls and gets the stored result.
	code, view := callTool(t, cs, "get_call_status", map[string]any{"call_id": id}, "")
	if code != "ALLOWED" || view["status"] != "approved" || view["executed"] != true || view["result"].(map[string]any)["email"] != e.emailA {
		t.Fatalf("status: %s %v", code, view)
	}
	if _, leaked := view["decided_by"]; leaked {
		t.Fatal("the agent learns who approved")
	}
	// The audit log has the request, the decision and the execution, linked by
	// call_id (and the agent's poll, filed under the call; hide_system leaves it out).
	rows := e.auditRows(e.tenantA, "call_id="+id+"&hide_system=1")
	got := map[string]map[string]any{}
	for _, r := range rows {
		got[r["decision"].(string)+"/"+r["stage"].(string)] = r
	}
	if len(rows) != 3 || got["PENDING_APPROVAL/risk"] == nil || got["APPROVED/approval"]["actor"] != "user_it" ||
		got["ALLOWED/execute"]["actor"] != "user_it" || got["ALLOWED/execute"]["trace_id"] != "trace-approve" {
		t.Fatalf("audit rows %v", rows)
	}
}

func TestRejectedAndExpiredNeverExecute(t *testing.T) {
	t.Run("rejected", func(t *testing.T) {
		e := newEnv(t, generous)
		agent := e.createAgent(e.tenantA, resetTool)
		cs := e.session(e.agentToken(agent))
		id := hold(t, cs, e.emailA, "")
		status, body := e.decide(e.tenantA, id, "reject", map[string]any{"reason": "not requested by the user"})
		if a := approval(t, body); status != 200 || a["status"] != "rejected" || a["reason"] != "not requested by the user" || a["executed_at"] != nil {
			t.Fatalf("reject: %d %v", status, body)
		}
		if status, _ := e.decide(e.tenantA, id, "approve", nil); status != http.StatusConflict {
			t.Fatalf("approve after reject: %d", status)
		}
		if n := e.resetCount(e.tenantA, e.emailA); n != 0 {
			t.Fatalf("rejected call ran %d times", n)
		}
		if code, view := callTool(t, cs, "get_call_status", map[string]any{"call_id": id}, ""); code != "ALLOWED" || view["status"] != "rejected" || view["executed"] != false {
			t.Fatalf("status %s %v", code, view)
		}
		if rows := e.auditRows(e.tenantA, "call_id="+id+"&decision=REJECTED"); len(rows) != 1 {
			t.Fatalf("rejection audit rows %v", rows)
		}
	})
	t.Run("expired", func(t *testing.T) {
		e := newEnvTTL(t, generous, time.Second)
		agent := e.createAgent(e.tenantA, resetTool)
		cs := e.session(e.agentToken(agent))
		id := hold(t, cs, e.emailA, "")
		time.Sleep(1200 * time.Millisecond)
		status, body := e.decide(e.tenantA, id, "approve", nil)
		if status != http.StatusConflict || approval(t, body)["status"] != "expired" {
			t.Fatalf("approve after expiry: %d %v", status, body)
		}
		if n := e.resetCount(e.tenantA, e.emailA); n != 0 {
			t.Fatalf("expired call ran %d times", n)
		}
		_, list := e.do("GET", "/v1/approvals?status=expired", e.humanToken(e.tenantA, "conduit-api"), nil)
		if items := list["approvals"].([]any); len(items) != 1 || list["pending_count"].(float64) != 0 {
			t.Fatalf("expired list %v", list)
		}
		// Sending it again after expiry is a new held call.
		if again := hold(t, cs, e.emailA, ""); again == id {
			t.Fatal("an expired call was revived")
		}
	})
}

func TestConcurrentDecisionsExactlyOnce(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, resetTool)
	cs := e.session(e.agentToken(agent))

	race := func(id string, verbs []string) map[int]int {
		var wg sync.WaitGroup
		var mu sync.Mutex
		statuses := map[int]int{}
		start := make(chan struct{})
		for _, verb := range verbs {
			wg.Go(func() {
				<-start
				status, _ := e.decide(e.tenantA, id, verb, nil)
				mu.Lock()
				statuses[status]++
				mu.Unlock()
			})
		}
		close(start)
		wg.Wait()
		return statuses
	}

	id := hold(t, cs, e.emailA, "")
	approves := make([]string, 20)
	for i := range approves {
		approves[i] = "approve"
	}
	if got := race(id, approves); got[200] != 1 || got[http.StatusConflict] != 19 {
		t.Fatalf("20 concurrent approvals: %v", got)
	}
	if n := e.resetCount(e.tenantA, e.emailA); n != 1 {
		t.Fatalf("reset_count %d after 20 concurrent approvals", n)
	}

	id2 := hold(t, cs, e.emailA, "second")
	mixed := []string{}
	for range 10 {
		mixed = append(mixed, "approve", "reject")
	}
	if got := race(id2, mixed); got[200] != 1 || got[http.StatusConflict] != 19 {
		t.Fatalf("approve vs reject: %v", got)
	}
	_, body := e.do("GET", "/v1/approvals/"+id2, e.humanToken(e.tenantA, "conduit-api"), nil)
	want := 1
	if approval(t, body)["status"] == "approved" {
		want = 2
	}
	if n := e.resetCount(e.tenantA, e.emailA); n != want {
		t.Fatalf("reset_count %d, want %d (%v)", n, want, approval(t, body)["status"])
	}
	if rows := e.auditRows(e.tenantA, "call_id="+id); len(rows) != 3 {
		t.Fatalf("one decision and one execution expected, audit has %d rows", len(rows))
	}
}

func TestApprovalsAreTenantScoped(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, resetTool)
	id := hold(t, e.session(e.agentToken(agent)), e.emailA, "")
	other := e.humanToken(e.tenantB, "conduit-api")
	for _, verb := range []string{"approve", "reject"} {
		if status, _ := e.decide(e.tenantB, id, verb, nil); status != http.StatusNotFound {
			t.Fatalf("cross-tenant %s: %d", verb, status)
		}
	}
	if status, _ := e.do("GET", "/v1/approvals/"+id, other, nil); status != http.StatusNotFound {
		t.Fatalf("cross-tenant read: %d", status)
	}
	if _, list := e.do("GET", "/v1/approvals", other, nil); len(list["approvals"].([]any)) != 0 {
		t.Fatalf("tenant B lists tenant A's held calls: %v", list)
	}
	if status, _ := e.do("GET", "/v1/approvals/not-a-uuid", e.humanToken(e.tenantA, "conduit-api"), nil); status != http.StatusNotFound {
		t.Fatalf("bad id: %d", status)
	}
	if status, _ := e.do("GET", "/v1/approvals?status=weird", e.humanToken(e.tenantA, "conduit-api"), nil); status != http.StatusBadRequest {
		t.Fatalf("bad filter: %d", status)
	}
	if n := e.resetCount(e.tenantA, e.emailA); n != 0 {
		t.Fatalf("cross-tenant decision ran the call")
	}
	// A held call for another tenant's address runs as NOT_FOUND, touching nothing.
	cross := hold(t, e.session(e.agentToken(agent)), e.emailB, "")
	status, body := e.decide(e.tenantA, cross, "approve", nil)
	if a := approval(t, body); status != 200 || a["error"] != "NOT_FOUND" || a["result"] != nil {
		t.Fatalf("approve cross-tenant target: %d %v", status, a)
	}
	if n := e.resetCount(e.tenantB, e.emailB); n != 0 {
		t.Fatalf("tenant B's account was reset")
	}
}

func TestOnlyTheCallingAgentReadsItsCall(t *testing.T) {
	e := newEnv(t, generous)
	owner := e.createAgent(e.tenantA, resetTool)
	id := hold(t, e.session(e.agentToken(owner)), e.emailA, "")

	sibling := e.createAgent(e.tenantA, resetTool, "search_documents")
	stranger := e.createAgent(e.tenantB, resetTool)
	for name, a := range map[string]agentCreds{"same tenant": sibling, "other tenant": stranger} {
		if code, p := callTool(t, e.session(e.agentToken(a)), "get_call_status", map[string]any{"call_id": id}, ""); code != "NOT_FOUND" {
			t.Fatalf("%s agent read the call: %s %v", name, code, p)
		}
	}
	cs := e.session(e.agentToken(owner))
	if code, _ := callTool(t, cs, "get_call_status", map[string]any{"call_id": "nope"}, ""); code != "INVALID_ARGS" {
		t.Fatalf("bad call_id: %s", code)
	}
	if code, _ := callTool(t, cs, "get_call_status", map[string]any{"call_id": id, "tenant": e.tenantB}, ""); code != "INVALID_ARGS" {
		t.Fatalf("smuggled tenant: %s", code)
	}
	if code, view := callTool(t, cs, "get_call_status", map[string]any{"call_id": id}, ""); code != "ALLOWED" || view["status"] != "pending" {
		t.Fatalf("owner: %s %v", code, view)
	}
	// get_call_status is audited like any call; the second INVALID_ARGS in the
	// same minute is summarised into the first one's row.
	rows := e.auditRows(e.tenantA, "tool=get_call_status&agent_id="+owner.id)
	if len(rows) != 2 || rows[0]["decision"] != "ALLOWED" || rows[1]["decision"] != "INVALID_ARGS" || rows[1]["suppressed_count"] != 1.0 {
		t.Fatalf("get_call_status audit rows: %v", rows)
	}
}

func TestDecisionsAreHumanOnly(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, resetTool)
	agentTok := e.agentToken(agent)
	id := hold(t, e.session(agentTok), e.emailA, "")

	// An agent token can't list, read or decide, not even its own call.
	for _, req := range []struct{ method, path string }{
		{"GET", "/v1/approvals"}, {"GET", "/v1/approvals/" + id},
		{"POST", "/v1/approvals/" + id + "/approve"}, {"POST", "/v1/approvals/" + id + "/reject"},
	} {
		if status, _ := e.do(req.method, req.path, agentTok, map[string]any{}); status != http.StatusUnauthorized {
			t.Fatalf("agent token on %s %s: %d", req.method, req.path, status)
		}
	}
	// And MCP has no tool that decides.
	res, err := e.session(agentTok).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range res.Tools {
		if strings.Contains(tl.Name, "approve") || strings.Contains(tl.Name, "reject") || strings.Contains(tl.Name, "decide") {
			t.Fatalf("agent sees a deciding tool: %s", tl.Name)
		}
	}
	// A human token can't use the agent status path: /mcp is agent-only.
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "get_call_status", "arguments": map[string]any{"call_id": id}}})
	req, _ := http.NewRequest("POST", e.url+"/mcp", strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+e.humanToken(e.tenantA, "conduit-api"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("human token on get_call_status: %d", resp.StatusCode)
	}
	if n := e.resetCount(e.tenantA, e.emailA); n != 0 {
		t.Fatal("call ran without a human decision")
	}
}

func TestAgentLosingTheGrantCantBeApproved(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, resetTool)
	id := hold(t, e.session(e.agentToken(agent)), e.emailA, "")
	human := e.humanToken(e.tenantA, "conduit-api")
	if status, _ := e.do("DELETE", "/v1/grants?agent_id="+agent.id+"&tool="+resetTool, human, nil); status != http.StatusNoContent {
		t.Fatalf("revoke grant: %d", status)
	}
	if status, body := e.decide(e.tenantA, id, "approve", nil); status != http.StatusConflict || approval(t, body)["status"] != "pending" {
		t.Fatalf("approve without grant: %d %v", status, body)
	}
	if status, _ := e.decide(e.tenantA, id, "reject", nil); status != 200 {
		t.Fatalf("reject without grant: %d", status)
	}
	if n := e.resetCount(e.tenantA, e.emailA); n != 0 {
		t.Fatal("ran without a grant")
	}
}

// The database enforces the status machine and write-once fields on its own.
func TestHeldCallRowsGuardThemselves(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, resetTool)
	cs := e.session(e.agentToken(agent))
	approved := hold(t, cs, e.emailA, "")
	if status, _ := e.decide(e.tenantA, approved, "approve", nil); status != 200 {
		t.Fatal("approve")
	}
	rejected := hold(t, cs, e.emailA, "again")
	if status, _ := e.decide(e.tenantA, rejected, "reject", nil); status != 200 {
		t.Fatal("reject")
	}
	pending := hold(t, cs, e.emailA, "third")
	_ = pending
	ctx := context.Background()
	for name, stmt := range map[string]string{
		"approved back to pending": `UPDATE tool_calls SET status = 'pending', decided_at = NULL, decided_by = NULL WHERE id::text = '` + approved + `'`,
		"rejected to approved":     `UPDATE tool_calls SET status = 'approved' WHERE id::text = '` + rejected + `'`,
		"re-decide approver":       `UPDATE tool_calls SET decided_by = 'mallory' WHERE id::text = '` + approved + `'`,
		"second execution record":  `UPDATE tool_calls SET result = '{"x":1}' WHERE id::text = '` + approved + `'`,
		"execute a rejected call":  `UPDATE tool_calls SET executed_at = now() WHERE id::text = '` + rejected + `'`,
		"change held args":         `UPDATE tool_calls SET args = '{"email":"x@y.z","reason":"r"}' WHERE id::text = '` + pending + `'`,
		"delete":                   `DELETE FROM tool_calls WHERE id::text = '` + approved + `'`,
	} {
		if _, err := e.st.Pool().Exec(ctx, stmt); err == nil {
			t.Fatalf("database accepted: %s", name)
		}
	}
}

// The sample directory is opt-in (audit CPR-16): a new workspace's first
// agent brings no fictional people unless it asks for them, as the helpdesk
// preset does. Then the planted-invoice story ends with an executed reset
// instead of NOT_FOUND, the results say they are sample data, and the
// workspace can remove them again. A workspace with a directory of its own
// (tenant A here) never gets the sample one.
func TestSampleDirectoryIsOptIn(t *testing.T) {
	e := newEnv(t, generous)
	ctx := context.Background()
	tenant := "wor_" + randHex(6)
	t.Cleanup(func() {
		for _, table := range []string{"mock_accounts", "directory_users"} {
			_, _ = e.st.Pool().Exec(context.Background(), `DELETE FROM `+table+` WHERE tenant_id = $1`, tenant)
		}
	})
	plain := e.createAgent(tenant, "lookup_user")
	if code, _ := callTool(t, e.session(e.agentToken(plain)), "lookup_user", map[string]any{"email": "dana.lee@acme.example"}, ""); code != "NOT_FOUND" {
		t.Fatalf("a plain agent seeded the sample directory: %s", code)
	}

	admin := e.humanToken(tenant, "conduit-api")
	status, body := e.do("POST", "/v1/agents", admin, map[string]any{"preset": "helpdesk-with-approval"})
	if status != http.StatusCreated {
		t.Fatalf("create from preset: %d %v", status, body)
	}
	created := body["agent"].(map[string]any)
	agent := agentCreds{id: created["id"].(string), clientID: created["client_id"].(string), secret: body["client_secret"].(string), tenant: tenant}
	cs := e.session(e.agentToken(agent))
	code, u := callTool(t, cs, "lookup_user", map[string]any{"email": "dana.lee@acme.example"}, "")
	if code != "ALLOWED" || u["name"] != "Dana Lee" || u["sample"] != true {
		t.Fatalf("lookup_user after the preset: %s %v", code, u)
	}
	const target = "finance-admin@acme.example"
	id := hold(t, cs, target, "trace-sample")
	status, body = e.decide(tenant, id, "approve", nil)
	a := approval(t, body)
	result := a["result"].(map[string]any)
	if status != 200 || a["error"] != nil || result["status"] != "reset_link_sent" || result["sample"] != true {
		t.Fatalf("approve in a new workspace: %d %v", status, a)
	}
	if n := e.resetCount(tenant, target); n != 1 {
		t.Fatalf("reset ran %d times", n)
	}
	if status, body := e.do("GET", "/v1/sample-directory", admin, nil); status != 200 || body["people"] != float64(5) || body["accounts"] != float64(6) {
		t.Fatalf("sample directory: %d %v", status, body)
	}
	// A second preset agent adds nothing twice.
	if status, _ := e.do("POST", "/v1/agents", admin, map[string]any{"preset": "support-triage"}); status != http.StatusCreated {
		t.Fatal(status)
	}
	if status, body := e.do("DELETE", "/v1/sample-directory", admin, nil); status != 200 || body["removed"] != float64(11) {
		t.Fatalf("clear: %d %v", status, body)
	}
	if code, _ := callTool(t, cs, "lookup_user", map[string]any{"email": "dana.lee@acme.example"}, ""); code != "NOT_FOUND" {
		t.Fatalf("lookup_user after clearing: %s", code)
	}
	events, err := adminlog.Recent(ctx, e.st.Pool(), tenant, 50)
	if err != nil {
		t.Fatal(err)
	}
	actions := map[string]int{}
	for _, ev := range events {
		actions[ev.Action]++
	}
	if actions["sample_data.add"] != 1 || actions["sample_data.clear"] != 1 {
		t.Fatalf("sample data events: %v", actions)
	}

	// Tenant A has its own directory: asking for samples adds none.
	if status, _ := e.do("POST", "/v1/sample-directory", e.humanToken(e.tenantA, "conduit-api"), nil); status != 200 {
		t.Fatal(status)
	}
	var tenantA int
	if err := e.st.Pool().QueryRow(ctx, `SELECT count(*) FROM mock_accounts WHERE tenant_id = $1`, e.tenantA).Scan(&tenantA); err != nil {
		t.Fatal(err)
	}
	if tenantA != 1 {
		t.Fatalf("a workspace with its own directory got the sample one: %d accounts", tenantA)
	}
	// Clearing never takes a workspace's own rows.
	if status, body := e.do("DELETE", "/v1/sample-directory", e.humanToken(e.tenantA, "conduit-api"), nil); status != 200 || body["removed"] != float64(0) {
		t.Fatalf("clear tenant A: %d %v", status, body)
	}
}
