package server_test

// Oversight end to end (Phase 8, W3): notifications, terminal states, the
// decision's context, policies at the risk gate, audit filters, collapsed
// polls, the refusal ring, export and retention. Real Postgres, a real MCP
// client and local HTTP receivers. Skipped without DATABASE_URL.

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samanx10/conduit/gateway/internal/audit"
	"github.com/samanx10/conduit/gateway/internal/notify"
	"github.com/samanx10/conduit/gateway/internal/ratelimit"
	"github.com/samanx10/conduit/gateway/internal/server"
)

// receiver is a webhook endpoint that keeps what it got.
type receiver struct {
	mu     sync.Mutex
	bodies []map[string]any
	sigs   []string
	raw    [][]byte
	srv    *httptest.Server
}

func newReceiver(t *testing.T) *receiver {
	r := &receiver{}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		r.mu.Lock()
		r.bodies, r.sigs, r.raw = append(r.bodies, m), append(r.sigs, req.Header.Get(notify.SignatureHeader)), append(r.raw, b)
		r.mu.Unlock()
		w.WriteHeader(200)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) types() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []string{}
	for _, b := range r.bodies {
		out = append(out, fmt.Sprint(b["type"]))
	}
	return out
}

func callMeta(t *testing.T, cs *sdk.ClientSession, name string, args map[string]any, meta sdk.Meta) (string, map[string]any) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: args, Meta: meta})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	payload := map[string]any{}
	_ = json.Unmarshal([]byte(res.Content[0].(*sdk.TextContent).Text), &payload)
	if res.IsError {
		return payload["code"].(string), payload
	}
	return "ALLOWED", payload
}

// The acceptance path: with nobody looking at the inbox, a held call shows
// in the count and posts a signed webhook; left past its TTL it gets an
// EXPIRED audit row and a call.expired webhook without anyone reading it.
func TestHeldCallNotifiesAndExpiresWithAudit(t *testing.T) {
	e := newEnvTTL(t, generous, time.Second)
	recv := newReceiver(t)
	admin := e.humanToken(e.tenantA, "conduit-api")
	status, body := e.do("POST", "/v1/settings/notifications", admin, map[string]any{
		"kind": "webhook", "name": "Ops", "url": recv.srv.URL + "/conduit"})
	if status != 201 || body["signing_secret"] == nil {
		t.Fatalf("create channel: %d %v", status, body)
	}
	secret := body["signing_secret"].(string)
	if status, _ := e.do("POST", "/v1/settings/notifications", e.roleToken(e.tenantA, "member"),
		map[string]any{"kind": "email", "name": "x", "recipients": []string{"a@b.example"}}); status != 403 {
		t.Fatalf("member creating a channel: %d", status)
	}

	agent := e.createAgent(e.tenantA, resetTool)
	cs := e.session(e.agentToken(agent))
	code, payload := callMeta(t, cs, resetTool, map[string]any{"email": e.emailA, "reason": "locked out"},
		sdk.Meta{"trace_id": "run-77", "trace_url": "https://tracebase.example/app/runs/77",
			"caller": map[string]any{"product": "tracebase", "agent": "it-triage", "version": "v3", "extra": "dropped"}})
	if code != "PENDING_APPROVAL" {
		t.Fatalf("hold: %s %v", code, payload)
	}
	id := payload["call_id"].(string)

	status, count := e.do("GET", "/v1/approvals/count", admin, nil)
	if status != 200 || count["pending_count"] != float64(1) || count["newest_call_id"] != id {
		t.Fatalf("count: %d %v", status, count)
	}
	if _, err := e.notify.DispatchDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := recv.types(); len(got) != 1 || got[0] != notify.EventHeld {
		t.Fatalf("webhooks after the hold: %v", got)
	}
	if err := notify.Verify(secret, recv.sigs[0], recv.raw[0], time.Minute, time.Now()); err != nil {
		t.Fatalf("signature: %v", err)
	}
	call := recv.bodies[0]["call"].(map[string]any)
	if call["call_id"] != id || call["trace_url"] != "https://tracebase.example/app/runs/77" ||
		recv.bodies[0]["links"].(map[string]any)["approval"] != "http://web.test/app/approvals?call="+id {
		t.Fatalf("held body: %v", recv.bodies[0])
	}

	time.Sleep(1100 * time.Millisecond)
	// The expirer is workspace-wide: other tests' calls may expire too.
	if n, err := e.approvals.ExpireDue(context.Background()); err != nil || n < 1 {
		t.Fatalf("expire: %d %v", n, err)
	}
	rows := e.auditRows(e.tenantA, "call_id="+id+"&decision=EXPIRED")
	if len(rows) != 1 || rows[0]["stage"] != "approval" || rows[0]["trace_url"] != "https://tracebase.example/app/runs/77" {
		t.Fatalf("EXPIRED rows: %v", rows)
	}
	if _, err := e.notify.DispatchDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := recv.types(); len(got) != 2 || got[1] != notify.EventExpired {
		t.Fatalf("webhooks after expiry: %v", got)
	}
	if _, count := e.do("GET", "/v1/approvals/count", admin, nil); count["pending_count"] != float64(0) {
		t.Fatalf("count after expiry: %v", count)
	}
}

// The person deciding sees the tool's description and risk, who asked (the
// caller's run link), and afterwards everyone sees who decided by name.
func TestDecisionContextAndNames(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, resetTool)
	cs := e.session(e.agentToken(agent))
	code, payload := callMeta(t, cs, resetTool, map[string]any{"email": e.emailA, "reason": "locked out"},
		sdk.Meta{"trace_url": "javascript:alert(1)", "caller": "not an object", "idempotency_key": "has space"})
	if code != "PENDING_APPROVAL" {
		t.Fatalf("hold: %s", code)
	}
	bad := payload["call_id"].(string)
	_, body := e.do("GET", "/v1/approvals/"+bad, e.humanToken(e.tenantA, "conduit-api"), nil)
	a := approval(t, body)
	if a["trace_url"] != nil || a["caller"] != nil || a["tool_risk"] != "high" ||
		!strings.Contains(a["tool_description"].(string), "password") {
		t.Fatalf("unsafe meta was kept, or context missing: %v", a)
	}
	priya := e.tokenWith(e.tenantA, "user_priya", map[string]any{"role": "admin", "name": "Priya Nair", "email": "priya@acme.example"})
	status, body := e.do("POST", "/v1/approvals/"+bad+"/reject", priya, map[string]any{"reason": "not requested"})
	a = approval(t, body)
	if status != 200 || a["decided_by"] != "user_priya" || a["decided_by_name"] != "Priya Nair" || a["decided_by_email"] != "priya@acme.example" {
		t.Fatalf("reject: %d %v", status, a)
	}
	rows := e.auditRows(e.tenantA, "call_id="+bad+"&decision=REJECTED")
	if len(rows) != 1 || rows[0]["actor"] != "user_priya" || rows[0]["actor_name"] != "Priya Nair" {
		t.Fatalf("audit: %v", rows)
	}
	// History filters by agent and tool.
	_, page := e.do("GET", "/v1/approvals?status=decided&tool="+resetTool+"&agent_id="+agent.id, priya, nil)
	if list := page["approvals"].([]any); len(list) != 1 {
		t.Fatalf("filtered history: %v", page)
	}
	_, page = e.do("GET", "/v1/approvals?status=decided&tool=lookup_user", priya, nil)
	if list := page["approvals"].([]any); len(list) != 0 {
		t.Fatalf("tool filter: %v", page)
	}
}

// withdraw_call from the agent that asked withdraws it; from another agent
// in the same workspace it is NOT_FOUND and changes nothing.
func TestWithdrawCallOverMCP(t *testing.T) {
	e := newEnv(t, generous)
	owner := e.createAgent(e.tenantA, resetTool)
	other := e.createAgent(e.tenantA, resetTool)
	cs, otherCS := e.session(e.agentToken(owner)), e.session(e.agentToken(other))
	id := hold(t, cs, e.emailA, "run-9")
	if code, _ := callTool(t, otherCS, "withdraw_call", map[string]any{"call_id": id}, ""); code != "NOT_FOUND" {
		t.Fatalf("other agent's withdraw: %s", code)
	}
	code, view := callTool(t, cs, "withdraw_call", map[string]any{"call_id": id, "reason": "run cancelled"}, "run-9")
	if code != "ALLOWED" || view["status"] != "withdrawn" || view["final"] != true {
		t.Fatalf("withdraw: %s %v", code, view)
	}
	status, body := e.decide(e.tenantA, id, "approve", nil)
	if status != 409 || approval(t, body)["status"] != "withdrawn" {
		t.Fatalf("approve after withdraw: %d %v", status, body)
	}
	rows := e.auditRows(e.tenantA, "call_id="+id+"&decision=WITHDRAWN")
	if len(rows) != 1 || rows[0]["actor"] != "agent:"+owner.id {
		t.Fatalf("withdraw audit: %v", rows)
	}
	if e.resetCount(e.tenantA, e.emailA) != 0 {
		t.Fatal("a withdrawn call ran")
	}
}

// Policies change what stage 6 does: hold a low-risk tool, deny one agent,
// let a high-risk tool through, and need a second person to approve.
func TestPoliciesAtTheRiskGate(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.humanToken(e.tenantA, "conduit-api")
	agent := e.createAgent(e.tenantA, "search_documents", resetTool)
	other := e.createAgent(e.tenantA, "search_documents")
	cs, otherCS := e.session(e.agentToken(agent)), e.session(e.agentToken(other))
	put := func(token string, body map[string]any) (int, map[string]any) {
		return e.do("PUT", "/v1/policies", token, body)
	}
	if status, _ := put(e.roleToken(e.tenantA, "member"), map[string]any{"tool": "search_documents", "mode": "hold"}); status != 403 {
		t.Fatalf("member sets a policy: %d", status)
	}
	if status, body := put(admin, map[string]any{"tool": "get_call_status", "mode": "deny"}); status != 400 {
		t.Fatalf("policy on a system tool: %d %v", status, body)
	}
	if status, body := put(admin, map[string]any{"tool": "search_documents", "mode": "hold", "ttl_seconds": 600}); status != 200 {
		t.Fatalf("put: %d %v", status, body)
	}
	code, payload := callTool(t, cs, "search_documents", map[string]any{"query": "refund"}, "")
	if code != "PENDING_APPROVAL" {
		t.Fatalf("held low-risk call: %s %v", code, payload)
	}
	expires, _ := time.Parse(time.RFC3339, payload["expires_at"].(string))
	if d := time.Until(expires); d < 9*time.Minute || d > 11*time.Minute {
		t.Fatalf("policy TTL not applied: %s", d)
	}
	status, body := put(admin, map[string]any{"tool": "search_documents", "agent_id": other.id, "mode": "deny"})
	if status != 200 {
		t.Fatalf("agent policy: %d %v", status, body)
	}
	if code, _ := callTool(t, otherCS, "search_documents", map[string]any{"query": "refund"}, ""); code != "DENIED" {
		t.Fatalf("denied agent: %s", code)
	}
	if status, _ := put(admin, map[string]any{"tool": resetTool, "mode": "allow"}); status != 200 {
		t.Fatal("allow")
	}
	if code, out := callTool(t, cs, resetTool, map[string]any{"email": e.emailA, "reason": "x"}, ""); code != "ALLOWED" ||
		e.resetCount(e.tenantA, e.emailA) != 1 {
		t.Fatalf("allowed high-risk call: %s %v", code, out)
	}
	// The creator (the admin token's subject made the agent) needs someone else.
	if status, _ := put(admin, map[string]any{"tool": resetTool, "mode": "hold", "require_distinct_from_creator": true}); status != 200 {
		t.Fatal("hold with second approver")
	}
	id := hold(t, cs, e.emailA, "")
	status, body = e.decide(e.tenantA, id, "approve", nil)
	if status != 409 || body["code"] != server.CodeSelfApproval {
		t.Fatalf("creator approving: %d %v", status, body)
	}
	second := e.tokenWith(e.tenantA, "user_second", map[string]any{"role": "admin", "name": "Sam"})
	if status, body := e.do("POST", "/v1/approvals/"+id+"/approve", second, nil); status != 200 {
		t.Fatalf("second admin approving: %d %v", status, body)
	}
	_, list := e.do("GET", "/v1/policies", e.roleToken(e.tenantA, "demo"), nil)
	if pols := list["policies"].([]any); len(pols) != 3 {
		t.Fatalf("policies: %v", list)
	}
	_, admins := e.do("GET", "/v1/audit/admin?action=policy.", admin, nil)
	if evs := admins["events"].([]any); len(evs) != 4 {
		t.Fatalf("policy.set events: %v", admins)
	}
}

// Repeated identical polls are one row with a count; system tools hide on
// request; time and call filters work; the export is the same rows.
func TestAuditFiltersPollsAndExport(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.humanToken(e.tenantA, "conduit-api")
	agent := e.createAgent(e.tenantA, "search_documents", resetTool)
	cs := e.session(e.agentToken(agent))
	id := hold(t, cs, e.emailA, "trace-x")
	for range 5 {
		if code, _ := callTool(t, cs, "get_call_status", map[string]any{"call_id": id}, "trace-x"); code != "ALLOWED" {
			t.Fatal(code)
		}
	}
	polls := e.auditRows(e.tenantA, "call_id="+id+"&tool=get_call_status")
	if len(polls) != 1 || polls[0]["repeat_count"] != float64(4) {
		t.Fatalf("polls: %v", polls)
	}
	if status, _ := e.decide(e.tenantA, id, "reject", nil); status != 200 {
		t.Fatal("reject")
	}
	// A changed state is a new row.
	callTool(t, cs, "get_call_status", map[string]any{"call_id": id}, "trace-x")
	callTool(t, cs, "get_call_status", map[string]any{"call_id": id}, "trace-x")
	if polls = e.auditRows(e.tenantA, "call_id="+id+"&tool=get_call_status"); len(polls) != 2 || polls[0]["repeat_count"] != float64(1) {
		t.Fatalf("polls after the decision: %v", polls)
	}
	if rows := e.auditRows(e.tenantA, "call_id="+id+"&hide_system=1"); len(rows) != 2 {
		t.Fatalf("hidden system tools: %v", rows)
	}
	for range 3 {
		callTool(t, cs, "search_documents", map[string]any{"query": "refund"}, "")
	}
	all := e.auditRows(e.tenantA, "limit=200")
	future := url.QueryEscape(time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	if rows := e.auditRows(e.tenantA, "since="+future); len(rows) != 0 {
		t.Fatalf("since the future: %d rows", len(rows))
	}
	past := url.QueryEscape(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	if rows := e.auditRows(e.tenantA, "since="+past+"&until="+future+"&limit=200"); len(rows) != len(all) {
		t.Fatalf("last hour: %d of %d", len(rows), len(all))
	}
	newest := int64(all[0]["id"].(float64))
	if rows := e.auditRows(e.tenantA, fmt.Sprintf("after=%d", newest-2)); len(rows) != 2 {
		t.Fatalf("live tail after %d: %v", newest-2, rows)
	}
	if status, _ := e.do("GET", "/v1/audit?since=yesterday", admin, nil); status != 400 {
		t.Fatal("bad since accepted")
	}

	// Export: the same rows, newest first, as CSV and NDJSON.
	get := func(path, token string) (*http.Response, []byte) {
		req, _ := http.NewRequest("GET", e.url+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}
	resp, b := get("/v1/audit/export?format=csv&limit=200", admin)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/csv") ||
		resp.Header.Get("X-Conduit-Export-Truncated") != "false" {
		t.Fatalf("export: %d %v", resp.StatusCode, resp.Header)
	}
	records, err := csv.NewReader(strings.NewReader(string(b))).ReadAll()
	if err != nil || len(records) != len(all)+1 || records[0][0] != "id" || records[1][0] != fmt.Sprint(newest) {
		t.Fatalf("csv: %d rows (want %d) %v", len(records)-1, len(all), err)
	}
	e.api.SetOversight(&server.Oversight{Notify: e.notify, Policies: e.policies, ExportCap: 3})
	resp, b = get("/v1/audit/export?format=ndjson", admin)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if resp.Header.Get("X-Conduit-Export-Truncated") != "true" || resp.Header.Get("X-Conduit-Export-Rows") != "3" || len(lines) != 3 {
		t.Fatalf("capped export: %v %d lines", resp.Header, len(lines))
	}
	var first audit.Event
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil || first.ID != newest {
		t.Fatalf("ndjson: %v %v", first.ID, err)
	}
	if resp, _ := get("/v1/audit/export", e.roleToken(e.tenantA, "demo")); resp.StatusCode != 403 {
		t.Fatalf("demo export: %d", resp.StatusCode)
	}
	if resp, _ := get("/v1/audit/export?format=xml", admin); resp.StatusCode != 400 {
		t.Fatalf("bad format: %d", resp.StatusCode)
	}

	// Admin changes: the agent and its grants, newest first, filterable.
	_, admins := e.do("GET", "/v1/audit/admin?action=grant.", admin, nil)
	if evs := admins["events"].([]any); len(evs) != 2 || evs[0].(map[string]any)["action"] != "grant.add" {
		t.Fatalf("grant changes: %v", admins)
	}
	_, admins = e.do("GET", "/v1/audit/admin?target_type=agent&target_id="+agent.id, admin, nil)
	// Grants are filed under their agent: its creation and both grants.
	if evs := admins["events"].([]any); len(evs) != 3 || evs[2].(map[string]any)["action"] != "agent.create" {
		t.Fatalf("agent changes: %v", admins)
	}
	_, other := e.do("GET", "/v1/audit/admin", e.humanToken(e.tenantB, "conduit-api"), nil)
	if evs := other["events"].([]any); len(evs) != 0 {
		t.Fatalf("another workspace sees %d admin changes", len(evs))
	}
}

// Twenty refusals at once: one row, nineteen counted into it, the newest
// ten kept as samples with their trace ids.
func TestRefusalRingUnderConcurrency(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA) // no grants: every call is DENIED at stage 3
	cs := e.session(e.agentToken(agent))
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			callTool(t, cs, "search_documents", map[string]any{"query": fmt.Sprintf("q%d", i)}, fmt.Sprintf("trace-%02d", i))
		}()
	}
	wg.Wait()
	rows := e.auditRows(e.tenantA, "agent_id="+agent.id+"&decision=DENIED")
	if len(rows) != 1 || rows[0]["suppressed_count"] != float64(19) {
		t.Fatalf("summarised: %v", rows)
	}
	samples := rows[0]["samples"].([]any)
	if len(samples) != 10 {
		t.Fatalf("samples: %d", len(samples))
	}
	seen := map[string]bool{rows[0]["trace_id"].(string): true}
	for _, s := range samples {
		m := s.(map[string]any)
		tr, _ := m["trace_id"].(string)
		if !strings.HasPrefix(tr, "trace-") || len(m["args_sha256"].(string)) != 64 || !strings.Contains(m["preview"].(string), "query") || seen[tr] {
			t.Fatalf("sample %v", m)
		}
		seen[tr] = true
	}
}

// "Reject selected" decides each call once; re-request works only on an
// unknown outcome.
func TestBulkRejectAndRerequest(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, resetTool)
	cs := e.session(e.agentToken(agent))
	var ids []string
	for i := range 3 {
		ids = append(ids, hold(t, cs, fmt.Sprintf("u%d@%s.example", i, e.tenantA), ""))
	}
	admin := e.humanToken(e.tenantA, "conduit-api")
	if status, _ := e.do("POST", "/v1/approvals/"+ids[0]+"/approve", admin, nil); status != 200 {
		t.Fatal("approve")
	}
	status, body := e.do("POST", "/v1/approvals/reject", admin, map[string]any{
		"call_ids": append(ids, "00000000-0000-0000-0000-000000000000", ids[1]), "reason": "injection flood"})
	if status != 200 || body["rejected"] != float64(2) {
		t.Fatalf("bulk reject: %d %v", status, body)
	}
	results := body["results"].([]any)
	if len(results) != 4 || results[0].(map[string]any)["error"] == nil || results[3].(map[string]any)["error"] != "not found" {
		t.Fatalf("results %v", results)
	}
	if status, _ := e.do("POST", "/v1/approvals/reject", admin, map[string]any{"call_ids": []string{}}); status != 400 {
		t.Fatal("empty bulk reject")
	}
	status, body = e.do("POST", "/v1/approvals/"+ids[1]+"/rerequest", admin, nil)
	if status != 409 {
		t.Fatalf("re-request a rejected call: %d %v", status, body)
	}
	// Make ids[2]'s twin approved-and-stuck, then sweep it.
	stuck := hold(t, cs, "stuck@"+e.tenantA+".example", "")
	if _, err := e.st.Pool().Exec(context.Background(), `UPDATE tool_calls SET status = 'approved', decided_by = 'user_it',
		decided_at = now() - interval '1 hour' WHERE id = $1::uuid`, stuck); err != nil {
		t.Fatal(err)
	}
	if n, err := e.approvals.SweepUnknown(context.Background(), time.Minute); err != nil || n != 1 {
		t.Fatalf("sweep: %d %v", n, err)
	}
	status, body = e.do("POST", "/v1/approvals/"+stuck+"/rerequest", admin, nil)
	if status != 201 || approval(t, body)["retry_of"] != stuck || approval(t, body)["status"] != "pending" {
		t.Fatalf("re-request: %d %v", status, body)
	}
}

func gatewayLoginPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	u, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Skip("DATABASE_URL")
	}
	pw := os.Getenv("GATEWAY_DB_PASSWORD")
	if pw == "" {
		pw = "conduit-gateway-dev"
	}
	u.User = url.UserPassword("conduit_gateway_login", pw)
	pool, err := pgxpool.New(context.Background(), u.String())
	if err == nil {
		err = pool.Ping(context.Background())
	}
	if err != nil {
		t.Skipf("runtime login unavailable (run `migrate -logins up`): %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// Retention is the owner's call; the prune deletes only that workspace's
// rows older than the cutoff, only as the schema owner, and is recorded.
func TestRetentionAndPrune(t *testing.T) {
	e := newEnv(t, generous)
	ctx := context.Background()
	owner := e.roleToken(e.tenantA, "owner")
	if status, _ := e.do("PUT", "/v1/settings/retention", e.humanToken(e.tenantA, "conduit-api"), map[string]any{"retention_days": 30}); status != 403 {
		t.Fatalf("admin sets retention: %d", status)
	}
	if status, _ := e.do("PUT", "/v1/settings/retention", owner, map[string]any{"retention_days": 3}); status != 400 {
		t.Fatal("3 days accepted")
	}
	if status, body := e.do("PUT", "/v1/settings/retention", owner, map[string]any{"retention_days": 30}); status != 200 || body["retention_days"] != float64(30) {
		t.Fatalf("set retention: %d %v", status, body)
	}
	agent := e.createAgent(e.tenantA, "search_documents")
	pool := e.st.Pool()
	insert := func(tenant string, age time.Duration) {
		if _, err := pool.Exec(ctx, `INSERT INTO audit_events (tenant_id, agent_id, tool_name, decision, stage, total_us, created_at)
			VALUES ($1, $2::uuid, 'search_documents', 'ALLOWED', 'execute', 1, now() - $3::double precision * interval '1 second')`,
			tenant, agent.id, age.Seconds()); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		insert(e.tenantA, 40*24*time.Hour)
		insert(e.tenantB, 40*24*time.Hour)
	}
	insert(e.tenantA, 10*24*time.Hour)

	// The runtime login can't delete audit rows at all.
	runtimePool := gatewayLoginPool(t)
	_, err := audit.PruneTenant(ctx, runtimePool, e.tenantA, 30, time.Now())
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "42501" {
		t.Fatalf("prune as the runtime login: %v", err)
	}
	// Outside a prune, even the owner can't delete.
	if _, err := pool.Exec(ctx, `DELETE FROM audit_events WHERE tenant_id = $1`, e.tenantA); !errors.As(err, &pg) || pg.Code != "42501" {
		t.Fatalf("plain delete as the owner: %v", err)
	}
	res, err := audit.PruneTenant(ctx, pool, e.tenantA, 30, time.Now())
	if err != nil || res.Deleted != 3 {
		t.Fatalf("prune: %+v %v", res, err)
	}
	var left, otherLeft int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND created_at < now() - interval '30 days'`, e.tenantA).Scan(&left)
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE tenant_id = $1`, e.tenantB).Scan(&otherLeft)
	if left != 0 || otherLeft != 3 {
		t.Fatalf("after prune: %d old rows left here, %d in the other workspace", left, otherLeft)
	}
	_, info := e.do("GET", "/v1/settings/retention", e.roleToken(e.tenantA, "demo"), nil)
	last, _ := info["last_prune"].(map[string]any)
	if last == nil || last["deleted_events"] != float64(3) || last["finished_at"] == nil {
		t.Fatalf("retention info: %v", info)
	}
	_, admins := e.do("GET", "/v1/audit/admin?action="+audit.RetentionSet, owner, nil)
	if evs := admins["events"].([]any); len(evs) != 1 {
		t.Fatalf("retention change logged: %v", admins)
	}
}

func TestNotificationRoutes(t *testing.T) {
	e := newEnv(t, ratelimit.Limit{PerMinute: 1000, Burst: 1000})
	admin := e.humanToken(e.tenantA, "conduit-api")
	status, body := e.do("POST", "/v1/settings/notifications", admin, map[string]any{
		"kind": "email", "name": "Admins", "recipients": []string{"priya@acme.example"}, "events": []string{"call.held"}})
	if status != 201 || body["signing_secret"] != nil {
		t.Fatalf("create: %d %v", status, body)
	}
	id := body["channel"].(map[string]any)["id"].(string)
	if status, body := e.do("POST", "/v1/settings/notifications/"+id+"/test", admin, nil); status != 200 ||
		body["delivery"].(map[string]any)["state"] != "delivered" {
		t.Fatalf("test send (log only): %d %v", status, body)
	}
	if status, body := e.do("PUT", "/v1/settings/notifications/"+id, admin, map[string]any{"enabled": false}); status != 200 ||
		body["channel"].(map[string]any)["enabled"] != false {
		t.Fatalf("disable: %d %v", status, body)
	}
	if status, _ := e.do("PUT", "/v1/settings/notifications/"+id, admin, map[string]any{"url": "https://x"}); status != 400 {
		t.Fatal("unknown field accepted")
	}
	_, list := e.do("GET", "/v1/settings/notifications", e.roleToken(e.tenantA, "member"), nil)
	if chs := list["channels"].([]any); len(chs) != 1 || list["sealing"] != true {
		t.Fatalf("list: %v", list)
	}
	_, ds := e.do("GET", "/v1/settings/notifications/"+id+"/deliveries", admin, nil)
	if d := ds["deliveries"].([]any); len(d) != 1 {
		t.Fatalf("deliveries: %v", ds)
	}
	if status, _ := e.do("DELETE", "/v1/settings/notifications/"+id, e.humanToken(e.tenantB, "conduit-api"), nil); status != 404 {
		t.Fatal("deleted from another workspace")
	}
	if status, _ := e.do("DELETE", "/v1/settings/notifications/"+id, admin, nil); status != 204 {
		t.Fatal("delete")
	}
}
