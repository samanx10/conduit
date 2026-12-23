package server_test

// Integration tests for agent onboarding (Phase 8 W2): presets and the
// one-shot create, rotation, MCP keys, the discovery documents, agent groups,
// grant sets, test connection, last-seen times, the pepper rehash and the
// token endpoint's per-IP limit. Real Postgres, real MCP client.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/pgvector/pgvector-go"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/connect"
	"github.com/samanx10/conduit/gateway/internal/embed"
	"github.com/samanx10/conduit/gateway/internal/ratelimit"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/server"
)

// create posts to /v1/agents as an admin of tenant and returns the body.
func (e *env) create(tenant string, body map[string]any) (int, map[string]any) {
	e.t.Helper()
	return e.do("POST", "/v1/agents", e.humanToken(tenant, "conduit-api"), body)
}

func credsOf(tenant string, body map[string]any) agentCreds {
	a := body["agent"].(map[string]any)
	return agentCreds{id: a["id"].(string), clientID: a["client_id"].(string), secret: body["client_secret"].(string), tenant: tenant}
}

// sessionAt is an MCP session on path (/mcp or /mcp/key) with a bearer credential.
func (e *env) sessionAt(path, credential string) (*sdk.ClientSession, error) {
	client := sdk.NewClient(&sdk.Implementation{Name: "it", Version: "1"}, nil)
	cs, err := client.Connect(context.Background(), &sdk.StreamableClientTransport{
		Endpoint: e.url + path, HTTPClient: &http.Client{Transport: bearer{credential}}, MaxRetries: -1,
	}, nil)
	if err == nil {
		e.t.Cleanup(func() { _ = cs.Close() })
	}
	return cs, err
}

func toolNames(t *testing.T, cs *sdk.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, tl := range res.Tools {
		out = append(out, tl.Name)
	}
	sort.Strings(out)
	return out
}

func tokenStatus(t *testing.T, base, clientID, secret string) int {
	t.Helper()
	resp, err := http.PostForm(base+"/oauth/token", url.Values{"grant_type": {"client_credentials"}, "client_id": {clientID}, "client_secret": {secret}})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

func (e *env) actions(tenant string) map[string]int {
	e.t.Helper()
	events, err := adminlog.Recent(context.Background(), e.st.Pool(), tenant, 200)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]int{}
	for _, ev := range events {
		out[ev.Action]++
	}
	return out
}

func TestPresetsNameRealTools(t *testing.T) {
	e := newEnv(t, generous)
	status, body := e.do("GET", "/v1/presets", e.roleToken(e.tenantA, "demo"), nil)
	if status != 200 {
		t.Fatalf("presets: %d %v", status, body)
	}
	seen := map[string]bool{}
	for _, raw := range body["presets"].([]any) {
		p := raw.(map[string]any)
		seen[p["slug"].(string)] = true
		for _, tl := range p["tools"].([]any) {
			tool := tl.(map[string]any)
			if tool["available"] != true || (tool["risk"] != "low" && tool["risk"] != "high") {
				t.Errorf("preset %s names %v", p["slug"], tool)
			}
		}
	}
	for _, slug := range []string{"knowledge-reader", "support-triage", "helpdesk-with-approval", "tracebase", "custom"} {
		if !seen[slug] {
			t.Errorf("preset %s missing", slug)
		}
	}
}

func TestCreateFromPresetInOneRequest(t *testing.T) {
	e := newEnv(t, generous)
	status, body := e.create(e.tenantA, map[string]any{"preset": "knowledge-reader", "mcp_key": true})
	if status != http.StatusCreated {
		t.Fatalf("create: %d %v", status, body)
	}
	agent := body["agent"].(map[string]any)
	if agent["name"] != "knowledge-reader" || strings.Join(toStrings(body["grants"]), ",") != "get_passage,search_documents" {
		t.Fatalf("agent %v grants %v", agent, body["grants"])
	}
	c := body["connect"].(map[string]any)
	if c["mcp_key_url"] != e.url+"/mcp/key" || c["token_url"] != e.url+"/oauth/token" || c["web_url"] != "http://web.test" {
		t.Fatalf("connect urls: %v", c)
	}
	creds := credsOf(e.tenantA, body)
	g, _, id, secret, ok := connect.ParseConnectionString(c["connection_string"].(string))
	if !ok || g != e.url || id != creds.clientID || secret != creds.secret {
		t.Fatalf("connection string: %v %q %q", ok, g, id)
	}
	key := body["mcp_key"].(map[string]any)["key"].(string)
	snippets := c["snippets"].(map[string]any)
	if !strings.Contains(snippets["claude_code"].(string), key) || !strings.Contains(snippets["claude_desktop"].(string), "Bearer "+key) {
		t.Fatalf("snippets don't carry the new key: %v", snippets)
	}
	// The acceptance path: the Claude Code snippet's URL and key list exactly
	// the preset's tools (plus get_call_status and withdraw_call, which every agent has).
	cs, err := e.sessionAt("/mcp/key", key)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(toolNames(t, cs), ","); got != "get_call_status,get_passage,search_documents,withdraw_call" {
		t.Fatalf("tools/list with the key: %s", got)
	}
	// And the client credentials work too.
	if got := strings.Join(toolNames(t, e.session(e.agentToken(creds))), ","); got != "get_call_status,get_passage,search_documents,withdraw_call" {
		t.Fatalf("tools/list with a token: %s", got)
	}

	// The default name takes a suffix while the first agent is active.
	status, body = e.create(e.tenantA, map[string]any{"preset": "knowledge-reader"})
	if status != http.StatusCreated || body["agent"].(map[string]any)["name"] != "knowledge-reader-2" {
		t.Fatalf("second: %d %v", status, body["agent"])
	}
	if _, ok := body["mcp_key"]; ok {
		t.Fatal("a key was minted without being asked for")
	}
	// grants replaces the preset's list; custom with grants.
	status, body = e.create(e.tenantA, map[string]any{"preset": "custom", "name": "picker", "grants": []string{"lookup_user"}})
	if status != http.StatusCreated || strings.Join(toStrings(body["grants"]), ",") != "lookup_user" {
		t.Fatalf("custom: %d %v", status, body)
	}
	acts := e.actions(e.tenantA)
	if acts["agent.create"] != 3 || acts["grant.batch"] != 3 || acts["agent.mcp_key.create"] != 1 {
		t.Fatalf("admin events: %v", acts)
	}
}

func toStrings(v any) []string {
	out := []string{}
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func TestCreateIsAtomic(t *testing.T) {
	e := newEnv(t, generous)
	count := func() int {
		var n int
		if err := e.st.Pool().QueryRow(context.Background(), `SELECT count(*) FROM agents WHERE tenant_id = $1`, e.tenantA).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before, events := count(), len(e.actions(e.tenantA))
	for name, body := range map[string]map[string]any{
		"unknown tool":     {"name": "x", "grants": []string{"search_documents", "no_such_tool"}},
		"unknown preset":   {"preset": "nope"},
		"bad tool name":    {"grants": []string{"DROP TABLE"}},
		"unknown field":    {"name": "x", "colour": "red"},
		"too many groups":  {"name": "x", "groups": strings.Split(strings.Repeat("g,", 20)+"a,b,c,d,e,f,h,i,j,k,l,m,n,o,p,q,r,s,t,u,v", ",")},
		"control char":     {"name": "a\x00b"},
		"empty name":       {"name": "  "},
		"key days invalid": {"name": "x", "mcp_key": true, "mcp_key_days": 400},
	} {
		if status, body := e.create(e.tenantA, body); status != http.StatusBadRequest {
			t.Errorf("%s: %d %v", name, status, body)
		}
	}
	if count() != before || len(e.actions(e.tenantA)) != events {
		t.Fatal("a refused create left an agent or an admin event behind")
	}
}

func TestAgentCap(t *testing.T) {
	e := newEnvWith(t, generous, time.Hour, func(g *server.Governance) { g.Agents.MaxAgents = 2 })
	a := e.createAgent(e.tenantA)
	e.createAgent(e.tenantA)
	status, body := e.create(e.tenantA, map[string]any{"name": "third"})
	if status != http.StatusConflict || body["code"] != "AGENT_LIMIT" {
		t.Fatalf("over the cap: %d %v", status, body)
	}
	// Other tenants are not affected, and revoking frees a place.
	e.createAgent(e.tenantB)
	if status, _ := e.do("POST", "/v1/agents/"+a.id+"/revoke", e.humanToken(e.tenantA, "conduit-api"), nil); status != 200 {
		t.Fatal(status)
	}
	if status, body := e.create(e.tenantA, map[string]any{"name": "third"}); status != http.StatusCreated {
		t.Fatalf("after a revoke: %d %v", status, body)
	}
}

func TestRotateSecretKeepsTheAgent(t *testing.T) {
	e := newEnv(t, generous)
	old := e.createAgent(e.tenantA, "search_documents")
	admin := e.humanToken(e.tenantA, "conduit-api")

	status, body := e.do("POST", "/v1/agents/"+old.id+"/rotate-secret", admin, map[string]any{"keep_old_seconds": 2})
	if status != 200 {
		t.Fatalf("rotate: %d %v", status, body)
	}
	agent := body["agent"].(map[string]any)
	rotated := agentCreds{id: old.id, clientID: old.clientID, secret: body["client_secret"].(string), tenant: e.tenantA}
	if agent["id"] != old.id || agent["client_id"] != old.clientID || rotated.secret == old.secret ||
		strings.Join(toStrings(agent["grants"]), ",") != "search_documents" || body["old_secret_valid_until"] == nil {
		t.Fatalf("rotation changed the agent: %v", body)
	}
	if !strings.Contains(body["connect"].(map[string]any)["snippets"].(map[string]any)["curl_bash"].(string), rotated.secret) {
		t.Fatal("rotation response has no snippets with the new secret")
	}
	// Inside the overlap both secrets work.
	if tokenStatus(t, e.url, old.clientID, old.secret) != 200 || tokenStatus(t, e.url, old.clientID, rotated.secret) != 200 {
		t.Fatal("a secret was refused inside the overlap")
	}
	time.Sleep(2100 * time.Millisecond)
	if s := tokenStatus(t, e.url, old.clientID, old.secret); s != http.StatusUnauthorized {
		t.Fatalf("old secret after the overlap: %d", s)
	}
	if tokenStatus(t, e.url, old.clientID, rotated.secret) != 200 {
		t.Fatal("new secret refused")
	}
	// No overlap: the replaced secret stops at once.
	status, body = e.do("POST", "/v1/agents/"+old.id+"/rotate-secret", admin, map[string]any{"keep_old_seconds": 0})
	if status != 200 || body["old_secret_valid_until"] != nil {
		t.Fatalf("rotate without overlap: %d %v", status, body)
	}
	if s := tokenStatus(t, e.url, old.clientID, rotated.secret); s != http.StatusUnauthorized {
		t.Fatalf("secret replaced without overlap still works: %d", s)
	}
	if e.actions(e.tenantA)["agent.rotate"] != 2 {
		t.Fatal("rotations not in the admin log")
	}
	// A revoked agent can't be rotated back to life.
	e.do("POST", "/v1/agents/"+old.id+"/revoke", admin, nil)
	if status, body := e.do("POST", "/v1/agents/"+old.id+"/rotate-secret", admin, nil); status != http.StatusConflict || body["code"] != "AGENT_REVOKED" {
		t.Fatalf("rotate revoked: %d %v", status, body)
	}
	// Another tenant's agent is not found.
	if status, _ := e.do("POST", "/v1/agents/"+old.id+"/rotate-secret", e.humanToken(e.tenantB, "conduit-api"), nil); status != http.StatusNotFound {
		t.Fatalf("cross-tenant rotate: %d", status)
	}
}

func TestMCPKeys(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, "search_documents")
	admin := e.humanToken(e.tenantA, "conduit-api")
	status, body := e.do("POST", "/v1/agents/"+agent.id+"/mcp-keys", admin, map[string]any{"name": "laptop", "days": 30})
	if status != http.StatusCreated {
		t.Fatalf("create key: %d %v", status, body)
	}
	k := body["mcp_key"].(map[string]any)
	key, keyID := k["key"].(string), k["id"].(string)
	expires, _ := time.Parse(time.RFC3339Nano, k["expires_at"].(string))
	if !strings.HasPrefix(key, "cak_") || k["last4"] != key[len(key)-4:] || time.Until(expires) < 29*24*time.Hour || time.Until(expires) > 31*24*time.Hour {
		t.Fatalf("key: %v", k)
	}
	var stored string
	if err := e.st.Pool().QueryRow(context.Background(), `SELECT secret_hash FROM agent_mcp_keys WHERE id = $1`, keyID).Scan(&stored); err != nil ||
		strings.Contains(key, strings.TrimPrefix(stored, "$sha256$")) || strings.Contains(stored, key[37:]) {
		t.Fatalf("stored %q (%v)", stored, err)
	}

	// Works on /mcp/key and /mcp, survives far past a token's TTL (it has none).
	for _, path := range []string{"/mcp/key", "/mcp"} {
		cs, err := e.sessionAt(path, key)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if got := strings.Join(toolNames(t, cs), ","); got != "get_call_status,search_documents,withdraw_call" {
			t.Fatalf("%s: %s", path, got)
		}
		if code, _ := callTool(t, cs, "search_documents", map[string]any{"query": "refund"}, "key-"+path); code != "ALLOWED" {
			t.Fatalf("%s search: %s", path, code)
		}
	}
	// Never on the admin API.
	if status, _ := e.do("GET", "/v1/agents", key, nil); status != http.StatusUnauthorized {
		t.Fatalf("key on /v1: %d", status)
	}
	// The list never shows the secret, and records use.
	e.activity.Wait()
	status, body = e.do("GET", "/v1/agents/"+agent.id+"/mcp-keys", e.roleToken(e.tenantA, "demo"), nil)
	listed := body["keys"].([]any)[0].(map[string]any)
	if status != 200 || listed["last_used_at"] == nil || strings.Contains(mustJSON(body), key[37:]) {
		t.Fatalf("list: %d %v", status, body)
	}
	if status, _ := e.do("GET", "/v1/agents/"+agent.id+"/mcp-keys", e.humanToken(e.tenantB, "conduit-api"), nil); status != http.StatusNotFound {
		t.Fatalf("cross-tenant list: %d", status)
	}

	// Revoking the key stops the next request.
	if status, _ := e.do("POST", "/v1/agents/"+agent.id+"/mcp-keys/"+keyID+"/revoke", admin, nil); status != 200 {
		t.Fatal(status)
	}
	if _, err := e.sessionAt("/mcp/key", key); err == nil {
		t.Fatal("revoked key connected")
	}
	// An expired key, and a key whose agent is revoked, are refused too.
	expired := mintKey(t, e, admin, agent.id)
	if _, err := e.st.Pool().Exec(context.Background(),
		`UPDATE agent_mcp_keys SET created_at = now() - interval '2 days', expires_at = now() - interval '1 second' WHERE id = $1`,
		expired["id"]); err != nil {
		t.Fatal(err)
	}
	if _, err := e.sessionAt("/mcp/key", expired["key"].(string)); err == nil {
		t.Fatal("expired key connected")
	}
	live := mintKey(t, e, admin, agent.id)
	if _, err := e.sessionAt("/mcp/key", live["key"].(string)); err != nil {
		t.Fatalf("fresh key: %v", err)
	}
	e.do("POST", "/v1/agents/"+agent.id+"/revoke", admin, nil)
	if _, err := e.sessionAt("/mcp/key", live["key"].(string)); err == nil {
		t.Fatal("key of a revoked agent connected")
	}
	if status, body := e.do("POST", "/v1/agents/"+agent.id+"/mcp-keys", admin, nil); status != http.StatusConflict {
		t.Fatalf("key for a revoked agent: %d %v", status, body)
	}
	acts := e.actions(e.tenantA)
	if acts["agent.mcp_key.create"] != 3 || acts["agent.mcp_key.revoke"] != 1 {
		t.Fatalf("key events: %v", acts)
	}
}

func mintKey(t *testing.T, e *env, admin, agentID string) map[string]any {
	t.Helper()
	status, body := e.do("POST", "/v1/agents/"+agentID+"/mcp-keys", admin, nil)
	if status != http.StatusCreated {
		t.Fatalf("mint key: %d %v", status, body)
	}
	return body["mcp_key"].(map[string]any)
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestMCPKeyCap(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA)
	admin := e.humanToken(e.tenantA, "conduit-api")
	for range 10 {
		mintKey(t, e, admin, agent.id)
	}
	if status, body := e.do("POST", "/v1/agents/"+agent.id+"/mcp-keys", admin, nil); status != http.StatusConflict || body["code"] != "MCP_KEY_LIMIT" {
		t.Fatalf("11th key: %d %v", status, body)
	}
}

func TestDiscoveryDocuments(t *testing.T) {
	e := newEnv(t, generous)
	get := func(path string) (int, map[string]any) { return e.do("GET", path, "", nil) }

	status, body := get("/.well-known/conduit")
	if status != 200 || body["mcp_url"] != e.url+"/mcp" || body["web_url"] != "http://web.test" || body["token_url"] != e.url+"/oauth/token" || body["version"] == "" {
		t.Fatalf("conduit: %d %v", status, body)
	}
	status, body = get("/.well-known/oauth-protected-resource/mcp")
	if status != 200 || body["resource"] != e.url+"/mcp" || toStrings(body["authorization_servers"])[0] != e.url+"/oauth" {
		t.Fatalf("protected resource: %d %v", status, body)
	}
	status, body = get("/.well-known/oauth-authorization-server/oauth")
	if status != 200 || body["issuer"] != e.url+"/oauth" || body["token_endpoint"] != e.url+"/oauth/token" ||
		strings.Join(toStrings(body["grant_types_supported"]), ",") != "client_credentials" {
		t.Fatalf("authorization server: %d %v", status, body)
	}
	// Nothing at the origin's own metadata URLs, so static-header clients of
	// /mcp/key find no OAuth to start.
	for _, path := range []string{"/.well-known/oauth-authorization-server", "/.well-known/oauth-protected-resource",
		"/.well-known/oauth-protected-resource/mcp/key", "/.well-known/openid-configuration"} {
		if status, _ := get(path); status != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", path, status)
		}
	}
	// 401s: /mcp points at the metadata, /mcp/key doesn't.
	for path, want := range map[string]string{"/mcp": `resource_metadata="` + e.url + `/.well-known/oauth-protected-resource/mcp"`, "/mcp/key": ""} {
		req, _ := http.NewRequest("POST", e.url+path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer cak_bogus")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		challenge := resp.Header.Get("WWW-Authenticate")
		if resp.StatusCode != 401 || !strings.HasPrefix(challenge, "Bearer ") ||
			(want != "" && !strings.Contains(challenge, want)) || (want == "" && strings.Contains(challenge, "resource_metadata")) {
			t.Errorf("%s: %d %q", path, resp.StatusCode, challenge)
		}
	}
}

func TestUpdateAgentAndGroupsReachRetrieval(t *testing.T) {
	e := newEnv(t, generous)
	ctx := context.Background()
	// A restricted document in tenant A, visible to group "hr" only.
	var doc string
	if err := e.st.Pool().QueryRow(ctx, `INSERT INTO documents (tenant_id, title, source_uri, mime, status, acl)
		VALUES ($1, 'Salaries', $2, 'text/plain', 'ready', '{hr}') RETURNING id`, e.tenantA, "test://hr"+randHex(3)).Scan(&doc); err != nil {
		t.Fatal(err)
	}
	text := "Payroll bands for engineering are confidential salaryband material."
	vec, _ := embed.NewHashing(768).Embed(ctx, []string{text})
	if _, err := e.st.Pool().Exec(ctx, `INSERT INTO chunks (tenant_id, document_id, ord, text, embedding, acl)
		VALUES ($1, $2, 0, $3, $4, '{hr}')`, e.tenantA, doc, text, pgvector.NewVector(vec[0])); err != nil {
		t.Fatal(err)
	}
	agent := e.createAgent(e.tenantA, "search_documents")
	cs := e.session(e.agentToken(agent))
	titles := func() []string {
		code, payload := callTool(t, cs, "search_documents", map[string]any{"query": "salaryband payroll"}, "")
		if code != "ALLOWED" {
			t.Fatalf("search: %s", code)
		}
		out := []string{}
		for _, h := range payload["hits"].([]any) {
			out = append(out, h.(map[string]any)["title"].(string))
		}
		return out
	}
	if slices.Contains(titles(), "Salaries") {
		t.Fatal("an agent with no groups read a restricted document")
	}

	admin := e.humanToken(e.tenantA, "conduit-api")
	status, body := e.do("PATCH", "/v1/agents/"+agent.id, admin, map[string]any{"name": "hr-bot", "groups": []string{"hr", " hr ", ""}, "description": "Reads HR docs"})
	if status != 200 {
		t.Fatalf("patch: %d %v", status, body)
	}
	a := body["agent"].(map[string]any)
	if a["name"] != "hr-bot" || strings.Join(toStrings(a["groups"]), ",") != "hr" || a["description"] != "Reads HR docs" {
		t.Fatalf("patched: %v", a)
	}
	// The same token: groups are read from the agent row on every request.
	if !slices.Contains(titles(), "Salaries") {
		t.Fatal("the agent's new group did not reach retrieval")
	}
	// Another tenant's agent with the same group sees nothing of tenant A.
	other := e.createAgent(e.tenantB, "search_documents")
	e.do("PATCH", "/v1/agents/"+other.id, e.humanToken(e.tenantB, "conduit-api"), map[string]any{"groups": []string{"hr"}})
	code, payload := callTool(t, e.session(e.agentToken(other)), "search_documents", map[string]any{"query": "salaryband payroll"}, "")
	if code != "ALLOWED" || strings.Contains(mustJSON(payload), "Salaries") {
		t.Fatalf("tenant B with group hr: %s %v", code, payload)
	}
	// A no-op patch writes nothing; the earlier one wrote rename and groups.
	e.do("PATCH", "/v1/agents/"+agent.id, admin, map[string]any{"name": "hr-bot"})
	acts := e.actions(e.tenantA)
	if acts["agent.rename"] != 1 || acts["agent.groups"] != 1 {
		t.Fatalf("events: %v", acts)
	}
	if status, _ := e.do("PATCH", "/v1/agents/"+agent.id, e.humanToken(e.tenantB, "conduit-api"), map[string]any{"name": "x"}); status != http.StatusNotFound {
		t.Fatalf("cross-tenant patch: %d", status)
	}
}

func TestSetGrantsAndBatch(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.humanToken(e.tenantA, "conduit-api")
	a := e.createAgent(e.tenantA, "search_documents", "lookup_user")
	b := e.createAgent(e.tenantA)

	status, body := e.do("PUT", "/v1/agents/"+a.id+"/grants", admin, map[string]any{"tools": []string{"get_passage", "search_documents"}})
	if status != 200 || strings.Join(toStrings(body["added"]), ",") != "get_passage" || strings.Join(toStrings(body["removed"]), ",") != "lookup_user" {
		t.Fatalf("put grants: %d %v", status, body)
	}
	if got := strings.Join(toolNames(t, e.session(e.agentToken(a))), ","); got != "get_call_status,get_passage,search_documents,withdraw_call" {
		t.Fatalf("tools after put: %s", got)
	}
	if status, _ := e.do("PUT", "/v1/agents/"+a.id+"/grants", admin, map[string]any{"tools": []string{"nope_tool"}}); status != http.StatusBadRequest {
		t.Fatalf("unknown tool: %d", status)
	}

	status, body = e.do("POST", "/v1/grants/batch", admin, map[string]any{"changes": []map[string]any{
		{"agent_id": a.id, "tool": "lookup_user", "grant": true},
		{"agent_id": b.id, "tool": "search_documents", "grant": true},
		{"agent_id": b.id, "tool": "get_passage", "grant": true},
		{"agent_id": a.id, "tool": "get_passage", "grant": false},
	}})
	if status != 200 || len(body["changed"].([]any)) != 2 {
		t.Fatalf("batch: %d %v", status, body)
	}
	if got := strings.Join(toolNames(t, e.session(e.agentToken(b))), ","); got != "get_call_status,get_passage,search_documents,withdraw_call" {
		t.Fatalf("b after batch: %s", got)
	}
	// All or nothing: an agent of another tenant fails the whole batch.
	other := e.createAgent(e.tenantB)
	status, _ = e.do("POST", "/v1/grants/batch", admin, map[string]any{"changes": []map[string]any{
		{"agent_id": b.id, "tool": "lookup_user", "grant": true},
		{"agent_id": other.id, "tool": "lookup_user", "grant": true},
	}})
	if status != http.StatusNotFound {
		t.Fatalf("cross-tenant batch: %d", status)
	}
	if got := strings.Join(toolNames(t, e.session(e.agentToken(b))), ","); strings.Contains(got, "lookup_user") {
		t.Fatalf("a refused batch changed grants: %s", got)
	}
	// create(2 grants) + put + batch(a) + batch(b) = 4 grant.batch events; the
	// two grant.add come from e.createAgent's single-grant calls.
	if acts := e.actions(e.tenantA); acts["grant.batch"] != 3 || acts["grant.add"] != 2 {
		t.Fatalf("grant events: %v", acts)
	}
}

func TestTestConnection(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.humanToken(e.tenantA, "conduit-api")
	bare := e.createAgent(e.tenantA)
	status, body := e.do("POST", "/v1/agents/"+bare.id+"/test", admin, map[string]any{"client_secret": bare.secret})
	if status != 200 || body["ok"] != true || body["no_grants"] != true || strings.Join(toStrings(body["tools"]), ",") != "get_call_status,withdraw_call" {
		t.Fatalf("bare: %d %v", status, body)
	}

	status, body = e.do("POST", "/v1/agents/"+bare.id+"/test", admin, map[string]any{"client_secret": "cs_wrong"})
	if status != 200 || body["ok"] != false || !strings.Contains(mustJSON(body["steps"]), "doesn't match") {
		t.Fatalf("wrong secret: %d %v", status, body)
	}

	reader := e.createAgent(e.tenantA, "search_documents")
	status, body = e.do("POST", "/v1/agents/"+reader.id+"/test", admin, map[string]any{"search": true})
	if status != 200 || body["ok"] != true || body["trace_id"] == nil {
		t.Fatalf("search: %d %v", status, body)
	}
	trace := body["trace_id"].(string)
	if rows := e.auditRows(e.tenantA, "trace_id="+trace); len(rows) != 1 || rows[0]["decision"] != "ALLOWED" || rows[0]["agent_id"] != reader.id {
		t.Fatalf("audit for the test search: %v", rows)
	}

	e.do("POST", "/v1/agents/"+reader.id+"/revoke", admin, nil)
	status, body = e.do("POST", "/v1/agents/"+reader.id+"/test", admin, nil)
	if status != 200 || body["ok"] != false || body["revoked"] != true {
		t.Fatalf("revoked: %d %v", status, body)
	}
	if status, _ := e.do("POST", "/v1/agents/"+reader.id+"/test", e.humanToken(e.tenantB, "conduit-api"), nil); status != http.StatusNotFound {
		t.Fatalf("cross-tenant test: %d", status)
	}
}

func TestLastSeenAndCallCounts(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, "search_documents")
	list := func() map[string]any {
		_, body := e.do("GET", "/v1/agents", e.humanToken(e.tenantA, "conduit-api"), nil)
		for _, raw := range body["agents"].([]any) {
			if a := raw.(map[string]any); a["id"] == agent.id {
				return a
			}
		}
		t.Fatal("agent not listed")
		return nil
	}
	if a := list(); a["last_token_at"] != nil || a["last_call_at"] != nil {
		t.Fatalf("never connected agent: %v", a)
	}
	cs := e.session(e.agentToken(agent))
	callTool(t, cs, "search_documents", map[string]any{"query": "refund"}, "")
	callTool(t, cs, "lookup_user", map[string]any{"email": "x@y.z"}, "")
	callTool(t, cs, "lookup_user", map[string]any{"email": "x@y.z"}, "")
	e.activity.Wait()
	a := list()
	counts := a["calls_24h"].(map[string]any)
	if a["last_token_at"] == nil || a["last_call_at"] == nil || counts["allowed"] != float64(1) || counts["denied"] != float64(2) {
		t.Fatalf("after calls: %v", a)
	}
}

func TestTokenIPLimitCountsOnlyFailures(t *testing.T) {
	e := newEnvWith(t, generous, time.Hour, func(g *server.Governance) { g.TokenIPLimit = ratelimit.Limit{PerMinute: 1, Burst: 2} })
	a, b := e.createAgent(e.tenantA), e.createAgent(e.tenantA)
	// Many good requests from one IP: never limited per IP.
	for range 5 {
		if tokenStatus(t, e.url, a.clientID, a.secret) != 200 || tokenStatus(t, e.url, b.clientID, b.secret) != 200 {
			t.Fatal("a good request was limited")
		}
	}
	for i := range 2 {
		if s := tokenStatus(t, e.url, a.clientID, "cs_wrong"); s != http.StatusUnauthorized {
			t.Fatalf("failure %d: %d", i, s)
		}
	}
	if s := tokenStatus(t, e.url, "agt_unknown", "cs_wrong"); s != http.StatusTooManyRequests {
		t.Fatalf("after the failure burst: %d", s)
	}
	if s := tokenStatus(t, e.url, b.clientID, b.secret); s != http.StatusTooManyRequests {
		t.Fatalf("an IP over its failure limit got through: %d", s)
	}
}

func TestPepperRehashesOnLogin(t *testing.T) {
	hasher, err := auth.NewSecretHasher("MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE=")
	if err != nil {
		t.Fatal(err)
	}
	plain := newEnv(t, generous)
	before := plain.createAgent(plain.tenantA) // argon2id: no pepper yet
	// The same database, a gateway restarted with CONDUIT_SECRET_PEPPER set.
	e := newEnvWith(t, generous, time.Hour, func(g *server.Governance) { g.Hasher = hasher })
	alg := func(id string) (string, string) {
		var a, h string
		if err := e.st.Pool().QueryRow(context.Background(), `SELECT secret_hash_alg, secret_hash FROM agents WHERE id = $1`, id).Scan(&a, &h); err != nil {
			t.Fatal(err)
		}
		return a, h
	}
	if a, h := alg(before.id); a != "argon2id" || !strings.HasPrefix(h, "$argon2id$") {
		t.Fatalf("before: %s %s", a, h)
	}
	if tokenStatus(t, e.url, before.clientID, before.secret) != 200 {
		t.Fatal("login with the old hash")
	}
	if a, h := alg(before.id); a != "hmac-sha256" || !strings.HasPrefix(h, "$hmac-sha256$") {
		t.Fatalf("not rehashed: %s %s", a, h)
	}
	if tokenStatus(t, e.url, before.clientID, before.secret) != 200 || tokenStatus(t, e.url, before.clientID, "cs_wrong") != 401 {
		t.Fatal("rehashed secret checks wrong")
	}
	after := e.createAgent(e.tenantA)
	_ = plain
	if a, _ := alg(after.id); a != "hmac-sha256" || tokenStatus(t, e.url, after.clientID, after.secret) != 200 {
		t.Fatalf("new agent under a pepper: %s", a)
	}
}

func TestToolRiskIsDeclared(t *testing.T) {
	e := newEnv(t, ratelimit.Limit{PerMinute: 60, Burst: 1})
	agent := e.createAgent(e.tenantA, "search_documents", "reset_password")
	cs := e.session(e.agentToken(agent))
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range res.Tools {
		risk, approval := tl.Meta["conduit/risk"], tl.Meta["conduit/approval"]
		switch tl.Name {
		case "reset_password":
			if risk != "high" || approval != "required" || tl.Annotations.ReadOnlyHint || tl.Annotations.DestructiveHint == nil ||
				!*tl.Annotations.DestructiveHint || !strings.Contains(tl.Description, "Requires human approval") {
				t.Errorf("reset_password: %+v %+v", tl.Meta, tl.Annotations)
			}
		case "search_documents", "get_call_status":
			if risk != "low" || approval != "none" || !tl.Annotations.ReadOnlyHint || strings.Contains(tl.Description, "approval:") {
				t.Errorf("%s: %+v %+v", tl.Name, tl.Meta, tl.Annotations)
			}
		}
	}
	// RATE_LIMITED says when to come back, in the payload and in _meta.
	callTool(t, cs, "search_documents", map[string]any{"query": "a"}, "")
	r, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: "search_documents", Arguments: map[string]any{"query": "b"}})
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	_ = json.Unmarshal([]byte(r.Content[0].(*sdk.TextContent).Text), &payload)
	ms, _ := payload["retry_after_ms"].(float64)
	if payload["code"] != "RATE_LIMITED" || ms <= 0 || ms > 61_000 || r.Meta["conduit/retry_after_ms"] == nil {
		t.Fatalf("rate limited: %v %v", payload, r.Meta)
	}
}

var _ = retrieval.ChunkID
