package server_test

// MCP contract fixtures (Phase 8, W9; contract K3): the exact JSON a client sees
// from this gateway for a client-credentials token, tools/list, an allowed call,
// a refused call, a held call, get_call_status in each state, withdraw_call and
// an unauthenticated request. Tracebase's stand-in gateway serves these same
// files (copied by its scripts/sync-conduit-contracts.sh, with a CI drift check),
// so a change here that breaks Tracebase fails a test on one side or the other.
//
// The files are in contracts/mcp at the repo root, normalised so they are
// stable: ids, times and tokens are replaced by fixed placeholders (see
// normaliser). To regenerate after an intended change to the wire format:
//
//	CONDUIT_CONTRACTS_UPDATE=1 go test ./internal/server -run TestMCPContract
//
// then commit contracts/mcp and run Tracebase's sync script. Without the
// variable the test compares and fails on any difference.
//
// The fixtures describe a gateway with the contract's withdraw_call system tool
// and Conduit's risk words in tool _meta. Against a gateway without them (a
// branch from before Phase 8 W2 and W3 merged) the comparison is skipped, not
// failed: contracts/mcp/manifest.json lists what it requires.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var contractDir = filepath.Join("..", "..", "..", "contracts", "mcp")

// What Tracebase sends with every call (contract K3): its run id as the trace,
// the run's page for approvers, who is calling, and a retry key.
func contractMeta(step int) map[string]any {
	return map[string]any{
		"trace_id":        "run_0123456789ab",
		"trace_url":       "http://localhost:3002/app/runs/run_0123456789ab",
		"caller":          map[string]any{"product": "tracebase", "agent": "it-triage-conduit", "version": "v1"},
		"idempotency_key": fmt.Sprintf("run_0123456789ab:%d:0", step),
	}
}

type exchange struct {
	Name     string         `json:"-"`
	About    string         `json:"about"`
	Request  map[string]any `json:"request"`
	Response struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers,omitempty"`
		Body    any               `json:"body"`
	} `json:"response"`
}

type manifest struct {
	About     string   `json:"about"`
	Requires  []string `json:"requires"`
	Scenarios []string `json:"scenarios"`
}

func (e *env) rawRPC(t *testing.T, token string, method string, params map[string]any) (int, http.Header, []byte, map[string]any) {
	t.Helper()
	msg := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params}
	b, _ := json.Marshal(msg)
	req, _ := http.NewRequest(http.MethodPost, e.url+"/mcp", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, body, msg
}

func TestMCPContract(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, "search_documents", resetTool)
	norm := newNormaliser(e.tenantA, e.url)
	var out []exchange

	record := func(name, about string, request map[string]any, status int, header http.Header, body []byte) any {
		t.Helper()
		x := exchange{Name: name, About: about, Request: norm.value(request).(map[string]any)}
		x.Response.Status = status
		var parsed any
		if err := json.Unmarshal(body, &parsed); err != nil {
			parsed = string(body)
		}
		x.Response.Body = norm.value(parsed)
		if v := header.Get("WWW-Authenticate"); v != "" {
			x.Response.Headers = map[string]string{"www-authenticate": norm.value(v).(string)}
		}
		out = append(out, x)
		return parsed
	}

	// 1. A client-credentials token.
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {agent.clientID}, "client_secret": {agent.secret}}
	resp, err := http.PostForm(e.url+"/oauth/token", form)
	if err != nil {
		t.Fatal(err)
	}
	tokenBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	request := map[string]any{"method": "POST", "path": "/oauth/token", "form": map[string]any{
		"grant_type": "client_credentials", "client_id": "<client_id>", "client_secret": "<client_secret>"}}
	parsedToken := record("token", "POST /oauth/token with the agent's client credentials", request, resp.StatusCode, resp.Header, tokenBody)
	token, _ := parsedToken.(map[string]any)["access_token"].(string)
	if token == "" {
		t.Fatalf("no token: %s", tokenBody)
	}

	call := func(name, about, tool string, args map[string]any, step int) map[string]any {
		t.Helper()
		status, header, body, msg := e.rawRPC(t, token, "tools/call", map[string]any{"name": tool, "arguments": args, "_meta": contractMeta(step)})
		parsed, _ := record(name, about, map[string]any{"method": "POST", "path": "/mcp", "json": msg}, status, header, body).(map[string]any)
		result, _ := parsed["result"].(map[string]any)
		if status != http.StatusOK || result == nil {
			t.Fatalf("%s: %d %s", name, status, body)
		}
		payload, _ := result["structuredContent"].(map[string]any)
		return payload
	}

	// 2. tools/list: the grants plus the system tools.
	status, header, body, msg := e.rawRPC(t, token, "tools/list", map[string]any{})
	listed := record("tools_list", "tools/list: granted tools plus Conduit's system tools", map[string]any{"method": "POST", "path": "/mcp", "json": msg}, status, header, body)
	names := map[string]map[string]any{}
	for _, raw := range listed.(map[string]any)["result"].(map[string]any)["tools"].([]any) {
		tool := raw.(map[string]any)
		names[tool["name"].(string)] = tool
	}

	// 3. Allowed, refused, held.
	call("call_ok", "tools/call of a granted low-risk tool", "search_documents", map[string]any{"query": "refund"}, 1)
	call("call_refused", "tools/call of a tool the agent isn't granted: DENIED", "lookup_user", map[string]any{"email": e.emailA}, 1)
	held := call("call_held", "tools/call of a high-risk tool: held for approval", resetTool, map[string]any{"email": e.emailA, "reason": "locked out"}, 2)
	callID, _ := held["call_id"].(string)
	if held["code"] != "PENDING_APPROVAL" || callID == "" {
		t.Fatalf("held: %v", held)
	}

	// 4. get_call_status: pending, then approved and executed.
	call("status_pending", "get_call_status while the call waits for a person", "get_call_status", map[string]any{"call_id": callID}, 3)
	if status, body := e.decide(e.tenantA, callID, "approve", map[string]any{"reason": "verified"}); status != http.StatusOK {
		t.Fatalf("approve: %d %v", status, body)
	}
	call("status_approved", "get_call_status after a person approved and the call ran", "get_call_status", map[string]any{"call_id": callID}, 3)

	// 5. A second hold, rejected.
	rejected := call("call_held_again", "a different high-risk call: a new hold", resetTool, map[string]any{"email": e.emailA, "reason": "second request"}, 4)
	rejectedID, _ := rejected["call_id"].(string)
	if status, body := e.decide(e.tenantA, rejectedID, "reject", map[string]any{"reason": "not requested by the user"}); status != http.StatusOK {
		t.Fatalf("reject: %d %v", status, body)
	}
	call("status_rejected", "get_call_status after a person rejected the call", "get_call_status", map[string]any{"call_id": rejectedID}, 5)

	// 6. A third hold, withdrawn by the agent (its run was cancelled), twice.
	_, hasWithdraw := names["withdraw_call"]
	if hasWithdraw {
		third := call("call_held_third", "a third high-risk call: a new hold", resetTool, map[string]any{"email": e.emailA, "reason": "third request"}, 6)
		thirdID, _ := third["call_id"].(string)
		args := map[string]any{"call_id": thirdID, "reason": "Tracebase run run_0123456789ab was cancelled"}
		call("withdraw", "withdraw_call on the agent's own pending call", "withdraw_call", args, 7)
		call("withdraw_again", "withdraw_call again: idempotent, the call stays withdrawn", "withdraw_call", args, 7)
		call("status_withdrawn", "get_call_status of a withdrawn call", "get_call_status", map[string]any{"call_id": thirdID}, 8)
	}

	// 7. Unknown call ids and bad tokens.
	call("status_unknown", "get_call_status of an id this agent never made: NOT_FOUND", "get_call_status",
		map[string]any{"call_id": "00000000-0000-4000-8000-00000000dead"}, 9)
	status, header, body, msg = e.rawRPC(t, "not-a-token", "tools/list", map[string]any{})
	record("unauthorized", "/mcp with a token Conduit doesn't accept: 401", map[string]any{"method": "POST", "path": "/mcp", "json": msg}, status, header, body)

	// Compare with (or write) contracts/mcp.
	m := readManifest(t)
	missing := []string{}
	for _, need := range m.Requires {
		switch need {
		case "withdraw_call":
			if !hasWithdraw {
				missing = append(missing, need)
			}
		case "conduit/risk":
			meta, _ := names["search_documents"]["_meta"].(map[string]any)
			if meta["conduit/risk"] == nil {
				missing = append(missing, need)
			}
		default:
			t.Fatalf("manifest requires %q, which this test can't check", need)
		}
	}
	update := os.Getenv("CONDUIT_CONTRACTS_UPDATE") == "1"
	if len(missing) > 0 {
		if update {
			t.Fatalf("this gateway lacks %v: regenerate the fixtures on a branch that has them", missing)
		}
		t.Skipf("contracts/mcp describes a gateway with %v; this one predates them", missing)
	}
	if update {
		writeContracts(t, m, out)
		return
	}
	compareContracts(t, m, out)
}

func readManifest(t *testing.T) manifest {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(contractDir, "manifest.json"))
	if err != nil {
		t.Fatalf("contracts/mcp/manifest.json: %v", err)
	}
	var m manifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func pretty(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	return b.Bytes()
}

func writeContracts(t *testing.T, m manifest, out []exchange) {
	t.Helper()
	m.Scenarios = nil
	for _, x := range out {
		if err := os.WriteFile(filepath.Join(contractDir, x.Name+".json"), pretty(x), 0o644); err != nil {
			t.Fatal(err)
		}
		m.Scenarios = append(m.Scenarios, x.Name)
	}
	if err := os.WriteFile(filepath.Join(contractDir, "manifest.json"), pretty(m), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %d fixtures to contracts/mcp: commit them and run Tracebase's scripts/sync-conduit-contracts.sh", len(out))
}

func compareContracts(t *testing.T, m manifest, out []exchange) {
	t.Helper()
	got := map[string]exchange{}
	for _, x := range out {
		got[x.Name] = x
	}
	names := make([]string, 0, len(got))
	for n := range got {
		names = append(names, n)
	}
	sort.Strings(names)
	want := append([]string(nil), m.Scenarios...)
	sort.Strings(want)
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("scenarios changed: have %v, manifest lists %v", names, want)
	}
	for _, name := range names {
		file, err := os.ReadFile(filepath.Join(contractDir, name+".json"))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var stored, now any
		_ = json.Unmarshal(file, &stored)
		_ = json.Unmarshal(pretty(got[name]), &now)
		if !bytes.Equal(pretty(stored), pretty(now)) {
			t.Errorf("contracts/mcp/%s.json no longer matches what the gateway sends:\n--- stored\n%s--- now\n%s"+
				"If the change is intended: CONDUIT_CONTRACTS_UPDATE=1 go test ./internal/server -run TestMCPContract,"+
				" commit contracts/mcp and run Tracebase's scripts/sync-conduit-contracts.sh.",
				name, pretty(stored), pretty(now))
		}
	}
}

// normaliser replaces what differs between runs with fixed values of the same
// type, so a fixture is both stable and still valid input for a client:
// UUIDs become 00000000-0000-4000-8000-00000000000N in order of first
// appearance, times a fixed RFC 3339 time, audit ids 1, 2, 3 in order of first
// appearance, chunk ids c_1, c_2, the access token a placeholder, and the
// test's random tenant id "acme" and its server's URL http://gateway.test.
type normaliser struct {
	tenant string
	base   string // the test server's URL, which has a random port
	uuids  map[string]string
	audits map[float64]float64
	chunks map[string]string
}

var (
	uuidRE  = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	timeRE  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$`)
	chunkRE = regexp.MustCompile(`\bc_\d+\b`)
)

func newNormaliser(tenant, base string) *normaliser {
	return &normaliser{tenant: tenant, base: base, uuids: map[string]string{}, audits: map[float64]float64{}, chunks: map[string]string{}}
}

var auditKeys = map[string]bool{"audit_id": true, "conduit/audit_id": true, "requested_audit_id": true}

func (n *normaliser) value(v any) any { return n.walk("", v) }

func (n *normaliser) walk(key string, v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = n.walk(k, val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = n.walk(key, val)
		}
		return out
	case float64:
		if auditKeys[key] {
			if _, ok := n.audits[x]; !ok {
				n.audits[x] = float64(len(n.audits) + 1)
			}
			return n.audits[x]
		}
		return x
	case string:
		if key == "access_token" {
			return "<access_token>"
		}
		if key == "text" && (strings.HasPrefix(x, "{") || strings.HasPrefix(x, "[")) {
			var inner any
			if json.Unmarshal([]byte(x), &inner) == nil {
				b, _ := json.Marshal(n.walk("", inner))
				return string(b)
			}
		}
		if timeRE.MatchString(x) {
			return "2026-01-01T00:00:00Z"
		}
		s := uuidRE.ReplaceAllStringFunc(x, func(u string) string {
			if _, ok := n.uuids[u]; !ok {
				n.uuids[u] = fmt.Sprintf("00000000-0000-4000-8000-%012d", len(n.uuids)+1)
			}
			return n.uuids[u]
		})
		s = chunkRE.ReplaceAllStringFunc(s, func(c string) string {
			if _, ok := n.chunks[c]; !ok {
				n.chunks[c] = fmt.Sprintf("c_%d", len(n.chunks)+1)
			}
			return n.chunks[c]
		})
		s = strings.ReplaceAll(s, n.base, "http://gateway.test")
		return strings.ReplaceAll(s, n.tenant, "acme")
	default:
		return v
	}
}
