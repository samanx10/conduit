package server_test

// Integration tests for config as code (Phase 10, ADR-011): plan, apply and
// export over HTTP against a real Postgres, with the real store, approvals
// and admin log underneath.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/auth"
	cfgcode "github.com/samanx10/conduit/gateway/internal/manifest"
	"github.com/samanx10/conduit/gateway/internal/server"
)

// manifestDoc is a manifest as the CLI sends it.
type manifestDoc map[string]any

// configCall sends body (a manifest, or raw JSON as a string) with optional
// headers and returns the status and the decoded response.
func (e *env) configCall(method, path, bearer string, body any, headers map[string]string) (int, map[string]any) {
	e.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rd = strings.NewReader(string(raw))
	}
	req, _ := http.NewRequest(method, e.url+path, rd)
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// apply applies m as an admin of tenant and fails the test unless it worked.
func (e *env) apply(tenant string, m any, query string) map[string]any {
	e.t.Helper()
	status, body := e.configCall("POST", "/v1/config/apply"+query, e.humanToken(tenant, "conduit-api"), m, nil)
	if status != http.StatusOK || body["applied"] != true {
		e.t.Fatalf("apply: %d %v", status, body)
	}
	return body
}

func (e *env) plan(tenant string, m any, query string) map[string]any {
	e.t.Helper()
	status, body := e.configCall("POST", "/v1/config/plan"+query, e.humanToken(tenant, "conduit-api"), m, nil)
	if status != http.StatusOK {
		e.t.Fatalf("plan: %d %v", status, body)
	}
	return body
}

// changes indexes a plan's changes by kind:key.
func changes(body map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, raw := range body["changes"].([]any) {
		c := raw.(map[string]any)
		out[c["kind"].(string)+":"+c["key"].(string)] = c
	}
	return out
}

func summary(body map[string]any) map[string]int {
	out := map[string]int{}
	for k, v := range body["summary"].(map[string]any) {
		out[k] = int(v.(float64))
	}
	return out
}

// agentsByName reads GET /v1/agents.
func (e *env) agentsByName(tenant string) map[string]map[string]any {
	e.t.Helper()
	status, body := e.do("GET", "/v1/agents", e.roleToken(tenant, "demo"), nil)
	if status != 200 {
		e.t.Fatalf("list agents: %d %v", status, body)
	}
	out := map[string]map[string]any{}
	for _, raw := range body["agents"].([]any) {
		a := raw.(map[string]any)
		if a["revoked_at"] == nil {
			out[a["name"].(string)] = a
		}
	}
	return out
}

func (e *env) policiesByKey(tenant string) map[string]map[string]any {
	e.t.Helper()
	status, body := e.do("GET", "/v1/policies", e.roleToken(tenant, "demo"), nil)
	if status != 200 {
		e.t.Fatalf("list policies: %d %v", status, body)
	}
	out := map[string]map[string]any{}
	for _, raw := range body["policies"].([]any) {
		p := raw.(map[string]any)
		key := p["tool"].(string)
		if name, ok := p["agent_name"].(string); ok {
			key += "@" + name
		}
		out[key] = p
	}
	return out
}

func (e *env) adminEvents(tenant string) int {
	e.t.Helper()
	var n int
	if err := e.st.Pool().QueryRow(context.Background(), `SELECT count(*) FROM admin_events WHERE tenant_id = $1`, tenant).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func drift(t *testing.T, resource map[string]any) []string {
	t.Helper()
	m, ok := resource["managed"].(map[string]any)
	if !ok {
		t.Fatalf("not managed: %v", resource)
	}
	out := []string{}
	for _, d := range m["drift"].([]any) {
		out = append(out, d.(string))
	}
	return out
}

var helpdesk = manifestDoc{
	"version": 1,
	"source":  map[string]any{"repo": "github.com/acme/agents", "path": "conduit.yaml", "commit": "4f2c1ab", "dirty": false},
	"agents": map[string]any{
		"triage-bot": map[string]any{"name": "Triage bot", "grants": []string{"search_documents", "lookup_user"}, "groups": []string{"it"},
			"mcp_key": map[string]any{"days": 30, "name": "CI"}},
		"reader": map[string]any{"preset": "knowledge-reader", "description": "Reads the docs."},
	},
	"policies": []any{
		map[string]any{"tool": resetTool, "mode": "hold", "ttl_seconds": 900, "require_distinct_from_creator": true},
		map[string]any{"tool": "lookup_user", "agent": "triage-bot", "mode": "allow"},
	},
}

// The same manifest applied twice: the first creates everything through the
// dashboard's code paths, the second is all noop and writes nothing at all.
func TestConfigApplyCreatesThenIsIdempotent(t *testing.T) {
	e := newEnv(t, generous)
	body := e.apply(e.tenantA, helpdesk, "")
	if s := summary(body); s["create"] != 4 || s["noop"] != 0 {
		t.Fatalf("first apply summary %v", s)
	}
	got := changes(body)
	for key, c := range got {
		if id, _ := c["id"].(string); id == "" {
			t.Errorf("%s applied without an id: %v", key, c)
		}
	}
	creds := body["credentials"].(map[string]any)
	triage := creds["triage-bot"].(map[string]any)
	reader := creds["reader"].(map[string]any)
	if triage["agent_id"] != got["agent:triage-bot"]["id"] || triage["client_secret"] == "" || !strings.HasPrefix(triage["mcp_key"].(string), "cak_") ||
		reader["mcp_key"] != nil || triage["connect"] == nil {
		t.Fatalf("credentials: %v", creds)
	}
	// The credentials work: the secret gets a token, the MCP key lists tools.
	if status := tokenStatus(t, e.url, triage["client_id"].(string), triage["client_secret"].(string)); status != 200 {
		t.Fatalf("token with the applied secret: %d", status)
	}
	cs, err := e.sessionAt("/mcp/key", triage["mcp_key"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if names := toolNames(t, cs); !slices.Contains(names, "lookup_user") || slices.Contains(names, "get_passage") {
		t.Fatalf("the agent has the file's grants: %v", names)
	}

	agents := e.agentsByName(e.tenantA)
	if a := agents["Triage bot"]; a == nil || strings.Join(drift(t, a), ",") != "" ||
		a["managed"].(map[string]any)["key"] != "triage-bot" ||
		a["managed"].(map[string]any)["source"].(map[string]any)["commit"] != "4f2c1ab" {
		t.Fatalf("managed agent: %v", a)
	}
	if a := agents["reader"]; a == nil || a["description"] != "Reads the docs." || len(drift(t, a)) != 0 {
		t.Fatalf("preset agent: %v", a)
	}
	pols := e.policiesByKey(e.tenantA)
	if p := pols[resetTool]; p == nil || p["mode"] != "hold" || p["ttl_seconds"] != 900.0 || p["managed"].(map[string]any)["key"] != resetTool {
		t.Fatalf("policy: %v", p)
	}
	if p := pols["lookup_user@Triage bot"]; p == nil || p["managed"].(map[string]any)["key"] != "lookup_user@triage-bot" {
		t.Fatalf("agent policy: %v", pols)
	}

	// The admin log has what the dashboard would have written, and one
	// config.apply with the counts, the source and the plan, never a secret.
	acts := e.actions(e.tenantA)
	for action, n := range map[string]int{adminlog.ConfigApply: 1, adminlog.AgentCreate: 2, adminlog.GrantBatch: 2,
		adminlog.AgentMCPCreate: 1, adminlog.PolicySet: 2} {
		if acts[action] != n {
			t.Errorf("%s: %d events, want %d (%v)", action, acts[action], n, acts)
		}
	}
	events, _ := adminlog.Recent(context.Background(), e.st.Pool(), e.tenantA, 50)
	for _, ev := range events {
		raw, _ := json.Marshal(ev.Detail)
		if strings.Contains(string(raw), triage["client_secret"].(string)) || strings.Contains(string(raw), "cak_") {
			t.Fatalf("a credential in the admin log: %s %s", ev.Action, raw)
		}
		if ev.Action == adminlog.ConfigApply && (ev.Detail["plan_id"] != body["plan_id"] || ev.Detail["create"] != 4.0 ||
			ev.Detail["source"].(map[string]any)["repo"] != "github.com/acme/agents" || ev.Actor != "user_it") {
			t.Errorf("config.apply detail: %+v", ev)
		}
	}

	// Again: nothing to do, nothing written, applied_at untouched.
	before := e.adminEvents(e.tenantA)
	appliedAt := agents["Triage bot"]["managed"].(map[string]any)["applied_at"]
	again := e.apply(e.tenantA, helpdesk, "")
	if s := summary(again); s["noop"] != 4 || s["create"]+s["update"]+s["adopt"]+s["delete"] != 0 {
		t.Fatalf("second apply: %v", again)
	}
	if len(again["credentials"].(map[string]any)) != 0 {
		t.Fatalf("credentials are shown once: %v", again["credentials"])
	}
	if after := e.adminEvents(e.tenantA); after != before {
		t.Fatalf("a no-op apply wrote %d admin events", after-before)
	}
	if at := e.agentsByName(e.tenantA)["Triage bot"]["managed"].(map[string]any)["applied_at"]; at != appliedAt {
		t.Fatalf("a no-op apply moved applied_at: %v -> %v", appliedAt, at)
	}
	// A new commit with the same content is still nothing to do.
	moved := manifestDoc{}
	for k, v := range helpdesk {
		moved[k] = v
	}
	moved["source"] = map[string]any{"commit": "abcdef0"}
	if s := summary(e.apply(e.tenantA, moved, "")); s["noop"] != 4 {
		t.Fatalf("same content from another commit: %v", s)
	}
}

// Dashboard agents and policies with the file's names are adopted: same id,
// now managed, with only the differing fields changed.
func TestConfigAdoptsDashboardResources(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.humanToken(e.tenantA, "conduit-api")
	status, created := e.create(e.tenantA, map[string]any{"name": "Docs bot", "grants": []string{"search_documents"}})
	if status != 201 {
		t.Fatalf("create: %d %v", status, created)
	}
	id := created["agent"].(map[string]any)["id"].(string)
	if status, body := e.do("PUT", "/v1/policies", admin, map[string]any{"tool": resetTool, "mode": "deny"}); status != 200 {
		t.Fatalf("policy: %d %v", status, body)
	}
	m := manifestDoc{"version": 1,
		"agents":   map[string]any{"docs": map[string]any{"name": "Docs bot", "grants": []string{"search_documents", "get_passage"}}},
		"policies": []any{map[string]any{"tool": resetTool, "mode": "deny"}},
	}
	plan := e.plan(e.tenantA, m, "")
	got := changes(plan)
	if c := got["agent:docs"]; c["action"] != "adopt" || c["id"] != id || len(c["fields"].([]any)) != 1 {
		t.Fatalf("plan: %v", c)
	}
	if c := got["policy:"+resetTool]; c["action"] != "adopt" || len(c["fields"].([]any)) != 0 {
		t.Fatalf("plan: %v", c)
	}
	body := e.apply(e.tenantA, m, "")
	if s := summary(body); s["adopt"] != 2 || len(body["credentials"].(map[string]any)) != 0 {
		t.Fatalf("apply: %v", body)
	}
	a := e.agentsByName(e.tenantA)["Docs bot"]
	if a["id"] != id || len(a["grants"].([]any)) != 2 || len(drift(t, a)) != 0 {
		t.Fatalf("adopted agent: %v", a)
	}
	if p := e.policiesByKey(e.tenantA)[resetTool]; p["managed"] == nil {
		t.Fatalf("adopted policy: %v", p)
	}
	if s := summary(e.plan(e.tenantA, m, "")); s["noop"] != 2 {
		t.Fatalf("after adopting: %v", s)
	}
	// Adopting writes no event of its own, so config.apply names what it
	// took on: the log can say since when a file manages the agent.
	events, _ := adminlog.Recent(context.Background(), e.st.Pool(), e.tenantA, 20)
	var applied []any
	for _, ev := range events {
		if ev.Action == adminlog.ConfigApply {
			applied, _ = ev.Detail["changes"].([]any)
		}
	}
	polID := e.policiesByKey(e.tenantA)[resetTool]["id"]
	want := []any{
		map[string]any{"kind": "agent", "key": "docs", "id": id, "action": "adopt"},
		map[string]any{"kind": "policy", "key": resetTool, "id": polID, "action": "adopt"},
	}
	if got, _ := json.Marshal(applied); string(got) != mustJSON(want) {
		t.Fatalf("config.apply changes: %s", got)
	}
}

// Two dashboard agents with the file agent's name: neither is adopted, and
// the apply changes nothing.
func TestConfigRefusesAmbiguousAdopt(t *testing.T) {
	e := newEnv(t, generous)
	var ids []string
	for range 2 {
		_, body := e.create(e.tenantA, map[string]any{"name": "Twin", "grants": []string{}})
		ids = append(ids, body["agent"].(map[string]any)["id"].(string))
	}
	before := e.adminEvents(e.tenantA)
	m := manifestDoc{"version": 1, "agents": map[string]any{"twin": map[string]any{"name": "Twin", "grants": []string{"search_documents"}}}}
	status, body := e.configCall("POST", "/v1/config/apply", e.humanToken(e.tenantA, "conduit-api"), m, nil)
	if status != http.StatusConflict || body["code"] != "ambiguous_adopt" || body["path"] != "agents.twin" ||
		!strings.Contains(body["detail"].(string), ids[0]) || !strings.Contains(body["detail"].(string), ids[1]) {
		t.Fatalf("ambiguous adopt: %d %v", status, body)
	}
	if e.adminEvents(e.tenantA) != before {
		t.Fatal("a refused apply wrote admin events")
	}
	if !strings.Contains(body["detail"].(string), "Add adopt: <id> to agents.twin") {
		t.Fatalf("the refusal says how to pick one: %v", body["detail"])
	}
}

// Dashboard agents that share a name export with adopt: <id>, so the export
// applies (each key adopts the agent it came from) and then plans all noop.
// adopt never reaches an agent that is managed, revoked or another
// workspace's, and a refused apply changes nothing.
func TestConfigAdoptByID(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.humanToken(e.tenantA, "conduit-api")
	var ids []string
	for _, grants := range [][]string{{"search_documents"}, {}} {
		_, body := e.create(e.tenantA, map[string]any{"name": "Twin", "grants": grants})
		ids = append(ids, body["agent"].(map[string]any)["id"].(string))
	}

	status, exported := e.do("GET", "/v1/config/export", e.roleToken(e.tenantA, "demo"), nil)
	agents, _ := exported["agents"].(map[string]any)
	adopts := map[string]string{} // key -> the id export wrote
	for _, key := range []string{"twin", "twin-2"} {
		doc, _ := agents[key].(map[string]any)
		adopts[key], _ = doc["adopt"].(string)
	}
	if status != 200 || len(agents) != 2 || !slices.Contains(ids, adopts["twin"]) || !slices.Contains(ids, adopts["twin-2"]) ||
		adopts["twin"] == adopts["twin-2"] {
		t.Fatalf("export: %d %v", status, exported)
	}
	raw, _ := json.Marshal(exported)
	plan := e.plan(e.tenantA, string(raw), "?prune=true")
	got := changes(plan)
	if s := summary(plan); s["adopt"] != 2 || s["create"]+s["update"]+s["delete"] != 0 ||
		got["agent:twin"]["id"] != adopts["twin"] || got["agent:twin-2"]["id"] != adopts["twin-2"] ||
		len(got["agent:twin"]["fields"].([]any)) != 0 || len(got["agent:twin-2"]["fields"].([]any)) != 0 {
		t.Fatalf("plan of the export: %v", plan["changes"])
	}
	if status, body := e.configCall("POST", "/v1/config/apply?prune=true", admin, string(raw), nil); status != 200 || summary(body)["adopt"] != 2 {
		t.Fatalf("apply the export: %d %v", status, body)
	}
	again := e.plan(e.tenantA, string(raw), "?prune=true")
	if s := summary(again); s["noop"] != 2 || s["adopt"] != 0 {
		t.Fatalf("after applying the export: %v", again["changes"])
	}
	for _, raw := range again["changes"].([]any) {
		if notes, _ := json.Marshal(raw.(map[string]any)["notes"]); !strings.Contains(string(notes), "adopt is done") {
			t.Fatalf("a done adopt is noted: %s", notes)
		}
	}
	_, view := e.do("GET", "/v1/agents/"+adopts["twin"], admin, nil)
	agentView, _ := view["agent"].(map[string]any)
	if m, _ := agentView["managed"].(map[string]any); m == nil || m["key"] != "twin" || len(m["drift"].([]any)) != 0 {
		t.Fatalf("adopted agent: %v", view)
	}

	// Refused: managed already (by twin), revoked, another workspace's.
	_, other := e.create(e.tenantA, map[string]any{"name": "Revoked", "grants": []string{}})
	revokedID := other["agent"].(map[string]any)["id"].(string)
	if status, body := e.do("POST", "/v1/agents/"+revokedID+"/revoke", admin, nil); status != 200 {
		t.Fatalf("revoke: %d %v", status, body)
	}
	_, theirs := e.create(e.tenantB, map[string]any{"name": "Theirs", "grants": []string{}})
	foreignID := theirs["agent"].(map[string]any)["id"].(string)
	before := e.adminEvents(e.tenantA)
	for id, detail := range map[string]string{
		adopts["twin"]: "is already managed in code with key twin",
		revokedID:      "No active agent in this workspace has id " + revokedID,
		foreignID:      "No active agent in this workspace has id " + foreignID,
	} {
		m := manifestDoc{"version": 1, "agents": map[string]any{"new-key": map[string]any{"adopt": id, "grants": []string{}}}}
		status, body := e.configCall("POST", "/v1/config/apply", admin, m, nil)
		errs, _ := body["errors"].([]any)
		if status != http.StatusBadRequest || body["code"] != "invalid_manifest" || body["path"] != "agents.new-key.adopt" ||
			len(errs) != 1 || errs[0].(map[string]any)["code"] != "invalid_adopt" || !strings.Contains(body["detail"].(string), detail) {
			t.Fatalf("adopt %s: %d %v", id, status, body)
		}
	}
	if e.adminEvents(e.tenantA) != before {
		t.Fatal("a refused apply wrote admin events")
	}
}

// prune revokes managed agents and deletes managed policies the file no
// longer has; what the dashboard made is never touched.
func TestConfigPruneTouchesOnlyManagedResources(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.humanToken(e.tenantA, "conduit-api")
	e.apply(e.tenantA, manifestDoc{"version": 1,
		"agents": map[string]any{"keep": map[string]any{"grants": []string{}}, "drop": map[string]any{"grants": []string{}}},
		"policies": []any{map[string]any{"tool": resetTool, "mode": "hold"},
			map[string]any{"tool": "lookup_user", "agent": "drop", "mode": "deny"}},
	}, "")
	if status, _ := e.create(e.tenantA, map[string]any{"name": "dashboard-bot", "grants": []string{}}); status != 201 {
		t.Fatal("dashboard create")
	}
	if status, body := e.do("PUT", "/v1/policies", admin, map[string]any{"tool": "search_documents", "mode": "deny"}); status != 200 {
		t.Fatalf("dashboard policy: %d %v", status, body)
	}
	only := manifestDoc{"version": 1, "agents": map[string]any{"keep": map[string]any{"grants": []string{}}}}

	// Without prune: a warning, nothing removed.
	plan := e.plan(e.tenantA, only, "")
	if s := summary(plan); s["delete"] != 0 || len(plan["warnings"].([]any)) != 2 {
		t.Fatalf("plan without prune: %v", plan)
	}
	e.apply(e.tenantA, only, "")
	if len(e.agentsByName(e.tenantA)) != 3 || len(e.policiesByKey(e.tenantA)) != 3 {
		t.Fatal("an apply without prune removed something")
	}

	body := e.apply(e.tenantA, only, "?prune=true")
	if s := summary(body); s["delete"] != 3 {
		t.Fatalf("prune: %v", body)
	}
	agents := e.agentsByName(e.tenantA)
	if agents["keep"] == nil || agents["drop"] != nil || agents["dashboard-bot"] == nil {
		t.Fatalf("after prune: %v", agents)
	}
	pols := e.policiesByKey(e.tenantA)
	if len(pols) != 1 || pols["search_documents"] == nil {
		t.Fatalf("prune kept the dashboard's policy only: %v", pols)
	}
	if acts := e.actions(e.tenantA); acts[adminlog.AgentRevoke] != 1 {
		t.Fatalf("a revoke through the dashboard's path: %v", acts)
	}
	// The revoked agent's key is free again: the file can bring it back.
	m := manifestDoc{"version": 1, "agents": map[string]any{"keep": map[string]any{"grants": []string{}}, "drop": map[string]any{"grants": []string{}}}}
	if c := changes(e.plan(e.tenantA, m, ""))["agent:drop"]; c["action"] != "create" {
		t.Fatalf("a revoked agent is invisible: %v", c)
	}
}

// If-Match: an apply of a plan the workspace has moved on from is refused
// with the fresh plan, which then applies.
func TestConfigApplyIfMatch(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.humanToken(e.tenantA, "conduit-api")
	e.apply(e.tenantA, helpdesk, "")
	changed := manifestDoc{"version": 1, "agents": map[string]any{
		"triage-bot": map[string]any{"name": "Triage bot", "grants": []string{"search_documents"}, "groups": []string{"it"}},
		"reader":     map[string]any{"preset": "knowledge-reader", "description": "Reads the docs."},
	}}
	old := e.plan(e.tenantA, changed, "")["plan_id"].(string)
	id := e.agentsByName(e.tenantA)["Triage bot"]["id"].(string)
	if status, body := e.do("PATCH", "/v1/agents/"+id, admin, map[string]any{"groups": []string{"hr"}}); status != 200 {
		t.Fatalf("dashboard edit: %d %v", status, body)
	}
	before := e.adminEvents(e.tenantA)
	status, body := e.configCall("POST", "/v1/config/apply", admin, changed, map[string]string{"If-Match": `"` + old + `"`})
	if status != http.StatusConflict || body["code"] != "plan_stale" {
		t.Fatalf("stale plan: %d %v", status, body)
	}
	fresh := body["plan"].(map[string]any)
	if fresh["plan_id"] == old || e.adminEvents(e.tenantA) != before {
		t.Fatalf("plan_stale returns a new plan and changes nothing: %v", fresh)
	}
	status, body = e.configCall("POST", "/v1/config/apply", admin, changed, map[string]string{"If-Match": fresh["plan_id"].(string)})
	if status != 200 || body["plan_id"] != fresh["plan_id"] {
		t.Fatalf("apply of the fresh plan: %d %v", status, body)
	}
}

// A dashboard edit to a managed agent or policy shows as drift; the next
// apply puts the file's values back and the drift is gone.
func TestConfigDashboardEditIsDriftThatApplyRestores(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.humanToken(e.tenantA, "conduit-api")
	e.apply(e.tenantA, helpdesk, "")
	triage := e.agentsByName(e.tenantA)["Triage bot"]
	id := triage["id"].(string)
	if status, body := e.do("PUT", "/v1/agents/"+id+"/grants", admin, map[string]any{"tools": []string{"search_documents"}}); status != 200 {
		t.Fatalf("grants: %d %v", status, body)
	}
	if status, body := e.do("PATCH", "/v1/agents/"+id, admin, map[string]any{"groups": []string{"hr"}}); status != 200 {
		t.Fatalf("groups: %d %v", status, body)
	}
	if status, body := e.do("PUT", "/v1/policies", admin, map[string]any{"tool": resetTool, "mode": "deny"}); status != 200 {
		t.Fatalf("policy: %d %v", status, body)
	}
	if got := drift(t, e.agentsByName(e.tenantA)["Triage bot"]); strings.Join(got, ",") != "grants,groups" {
		t.Fatalf("agent drift %v", got)
	}
	status, one := e.do("GET", "/v1/agents/"+id, e.roleToken(e.tenantA, "demo"), nil)
	if status != 200 || strings.Join(drift(t, one["agent"].(map[string]any)), ",") != "grants,groups" {
		t.Fatalf("GET /v1/agents/{id}: %d %v", status, one)
	}
	pol := e.policiesByKey(e.tenantA)[resetTool]
	if got := drift(t, pol); strings.Join(got, ",") != "mode,ttl_seconds,require_distinct_from_creator" {
		t.Fatalf("policy drift %v", got)
	}

	plan := e.plan(e.tenantA, helpdesk, "")
	c := changes(plan)["agent:triage-bot"]
	notes, _ := json.Marshal(c["notes"])
	if c["action"] != "update" || !strings.Contains(string(notes), "Changed in the dashboard since the last apply: grants, groups.") ||
		strings.Contains(string(notes), "mcp_key") {
		t.Fatalf("plan: %v", c)
	}
	e.apply(e.tenantA, helpdesk, "")
	triage = e.agentsByName(e.tenantA)["Triage bot"]
	if len(drift(t, triage)) != 0 || len(triage["grants"].([]any)) != 2 || triage["groups"].([]any)[0] != "it" {
		t.Fatalf("after apply: %v", triage)
	}
	if got := drift(t, e.policiesByKey(e.tenantA)[resetTool]); len(got) != 0 {
		t.Fatalf("policy drift after apply %v", got)
	}
	if acts := e.actions(e.tenantA); acts[adminlog.ConfigApply] != 2 {
		t.Fatalf("one config.apply per changing apply: %v", acts)
	}
}

// What export writes, applied back, only adopts or leaves alone, and then
// plans as all noop. Export carries no secrets.
func TestConfigExportRoundTrip(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.humanToken(e.tenantA, "conduit-api")
	e.apply(e.tenantA, helpdesk, "")
	for _, body := range []map[string]any{
		{"name": "Support triage", "preset": "support-triage", "description": "Routes tickets.", "groups": []string{"it", "hr"}},
		{"name": "custom-one", "grants": []string{}},
	} {
		if status, resp := e.create(e.tenantA, body); status != 201 {
			t.Fatalf("create: %d %v", status, resp)
		}
	}
	supportID := e.agentsByName(e.tenantA)["Support triage"]["id"].(string)
	if status, body := e.do("PUT", "/v1/policies", admin, map[string]any{"tool": "lookup_user", "agent_id": supportID, "mode": "deny"}); status != 200 {
		t.Fatalf("policy: %d %v", status, body)
	}

	status, exported := e.do("GET", "/v1/config/export", e.roleToken(e.tenantA, "demo"), nil)
	if status != 200 || exported["version"] != 1.0 {
		t.Fatalf("export: %d %v", status, exported)
	}
	raw, _ := json.Marshal(exported)
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "cak_") || strings.Contains(string(raw), "client_id") {
		t.Fatalf("export carries a credential: %s", raw)
	}
	agents := exported["agents"].(map[string]any)
	if agents["triage-bot"] == nil || agents["support-triage"] == nil || agents["custom-one"] == nil || agents["reader"] == nil {
		t.Fatalf("export keys: %v", agents)
	}

	plan := e.plan(e.tenantA, string(raw), "?prune=true")
	for key, c := range changes(plan) {
		if c["action"] != "adopt" && c["action"] != "noop" {
			t.Errorf("round trip plans %s for %s: %v", c["action"], key, c)
		}
		if c["action"] == "adopt" && len(c["fields"].([]any)) != 0 {
			t.Errorf("round trip adopts %s with changes: %v", key, c["fields"])
		}
	}
	if s := summary(plan); s["adopt"] != 3 || s["noop"] != 4 {
		t.Fatalf("round trip summary %v", s)
	}
	status, body := e.configCall("POST", "/v1/config/apply?prune=true", admin, string(raw), nil)
	if status != 200 || len(body["credentials"].(map[string]any)) != 0 {
		t.Fatalf("apply the export: %d %v", status, body)
	}
	if s := summary(e.plan(e.tenantA, string(raw), "?prune=true")); s["noop"] != 7 {
		t.Fatalf("after applying the export: %v", s)
	}
}

// A workspace's apply never sees another's agents: the same names in B are
// not adopted, B's managed keys are not matched, and B is left as it was.
func TestConfigIsolatesWorkspaces(t *testing.T) {
	e := newEnv(t, generous)
	if status, _ := e.create(e.tenantB, map[string]any{"name": "Shared", "grants": []string{}}); status != 201 {
		t.Fatal("create in B")
	}
	e.apply(e.tenantB, manifestDoc{"version": 1, "agents": map[string]any{"only-b": map[string]any{"grants": []string{}}},
		"policies": []any{map[string]any{"tool": resetTool, "mode": "deny"}}}, "")
	bBefore := e.adminEvents(e.tenantB)

	m := manifestDoc{"version": 1, "agents": map[string]any{
		"shared": map[string]any{"name": "Shared", "grants": []string{}},
		"only-b": map[string]any{"grants": []string{}},
	}, "policies": []any{map[string]any{"tool": resetTool, "mode": "hold"}}}
	if s := summary(e.plan(e.tenantA, m, "?prune=true")); s["create"] != 3 || s["adopt"]+s["update"]+s["delete"] != 0 {
		t.Fatalf("A's plan sees B: %v", s)
	}
	e.apply(e.tenantA, m, "?prune=true")
	if e.adminEvents(e.tenantB) != bBefore {
		t.Fatal("A's apply wrote to B")
	}
	b := e.agentsByName(e.tenantB)
	if b["Shared"]["managed"] != nil || b["only-b"] == nil || e.policiesByKey(e.tenantB)[resetTool]["mode"] != "deny" {
		t.Fatalf("B changed: %v", b)
	}
	_, exported := e.do("GET", "/v1/config/export", e.roleToken(e.tenantB, "demo"), nil)
	if agents := exported["agents"].(map[string]any); len(agents) != 2 {
		t.Fatalf("B's export: %v", agents)
	}
	// And A can't stop managing B's agent.
	bID := b["only-b"]["id"].(string)
	if status, _ := e.do("DELETE", "/v1/agents/"+bID+"/managed", e.humanToken(e.tenantA, "conduit-api"), nil); status != 404 {
		t.Fatalf("A unmanages B's agent: %d", status)
	}
}

// Who may do what: plan and export read (demo, read API keys), apply needs
// admin (the demo workspace stays read-only), and admin API keys apply as
// themselves.
func TestConfigRoles(t *testing.T) {
	e := newEnv(t, generous)
	m := manifestDoc{"version": 1, "agents": map[string]any{"ci-bot": map[string]any{"grants": []string{"search_documents"}}}}
	demo := e.roleToken(e.tenantA, "demo")
	member := e.roleToken(e.tenantA, "member")

	if status, body := e.configCall("POST", "/v1/config/plan", demo, m, nil); status != 200 || body["plan_id"] == nil {
		t.Fatalf("demo plans: %d %v", status, body)
	}
	status, body := e.configCall("POST", "/v1/config/apply", demo, m, nil)
	if status != 403 || body["detail"] != "The demo workspace is read-only. Sign up to make changes." {
		t.Fatalf("demo applies: %d %v", status, body)
	}
	status, body = e.configCall("POST", "/v1/config/apply", member, m, nil)
	if status != 403 || body["code"] != server.CodeForbiddenRole || body["required_role"] != "admin" {
		t.Fatalf("member applies: %d %v", status, body)
	}

	read, _ := e.apiKey(e.tenantA, "user_ci", "read")
	if status, body := e.configCall("POST", "/v1/config/plan", read, m, nil); status != 200 {
		t.Fatalf("read key plans: %d %v", status, body)
	}
	if status, body := e.do("GET", "/v1/config/export", read, nil); status != 200 {
		t.Fatalf("read key exports: %d %v", status, body)
	}
	if status, _ := e.configCall("POST", "/v1/config/apply", read, m, nil); status != 403 {
		t.Fatalf("read key applies: %d", status)
	}
	adminKey, keyID := e.apiKey(e.tenantA, "user_ci", "admin")
	status, body = e.configCall("POST", "/v1/config/apply", adminKey, m, nil)
	if status != 200 || summary(body)["create"] != 1 {
		t.Fatalf("admin key applies: %d %v", status, body)
	}
	events, _ := adminlog.Recent(context.Background(), e.st.Pool(), e.tenantA, 20)
	for _, ev := range events {
		if ev.Action == adminlog.ConfigApply && ev.Actor != "apikey:"+keyID {
			t.Fatalf("config.apply by %q, want the key", ev.Actor)
		}
	}
	var appliedBy string
	if err := e.st.Pool().QueryRow(context.Background(),
		`SELECT managed_by->>'applied_by' FROM agents WHERE tenant_id = $1 AND config_key = 'ci-bot'`, e.tenantA).Scan(&appliedBy); err != nil ||
		appliedBy != "apikey:"+keyID {
		t.Fatalf("applied_by %q (%v)", appliedBy, err)
	}
	if status, _ := e.do("DELETE", "/v1/agents/00000000-0000-0000-0000-000000000000/managed", member, nil); status != 403 {
		t.Fatalf("member stops managing: %d", status)
	}
}

func TestConfigRefusesBadManifests(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.humanToken(e.tenantA, "conduit-api")
	status, body := e.configCall("POST", "/v1/config/plan", admin, manifestDoc{"version": 1,
		"agents":   map[string]any{"triage": map[string]any{"grnats": []string{"search_documents"}, "groups": []string{"ok", "bad\u0007"}}},
		"policies": []any{map[string]any{"tool": "lookup_user", "agent": "ghost", "mode": "deny"}}}, nil)
	if status != 400 || body["code"] != "invalid_manifest" {
		t.Fatalf("invalid: %d %v", status, body)
	}
	paths := map[string]string{}
	for _, raw := range body["errors"].([]any) {
		p := raw.(map[string]any)
		paths[p["path"].(string)] = p["code"].(string)
	}
	if paths["agents.triage.grnats"] != "unknown_field" || paths["agents.triage.grants"] != "required" ||
		paths["agents.triage.groups"] != "invalid_value" {
		t.Fatalf("every problem with its path: %v", paths)
	}

	// The workspace's own rules: an unknown agent in a policy.
	status, body = e.configCall("POST", "/v1/config/plan", admin, manifestDoc{"version": 1,
		"policies": []any{map[string]any{"tool": "lookup_user", "agent": "ghost", "mode": "deny"}}}, nil)
	if status != 400 || body["errors"].([]any)[0].(map[string]any)["code"] != "unknown_agent" {
		t.Fatalf("unknown agent: %d %v", status, body)
	}
	for doc, code := range map[string]string{
		`{"version": 2}`:                "unsupported_manifest_version",
		`{"version": 1`:                 "invalid_json",
		`{"version": 1, "agents": []}`:  "invalid_manifest",
		`{"version": 1, "sources": {}}`: "invalid_manifest",
	} {
		if status, body := e.configCall("POST", "/v1/config/apply", admin, doc, nil); status != 400 || body["code"] != code {
			t.Errorf("%s: %d %v", doc, status, body)
		}
	}
	// A key twice is refused, not last-wins.
	status, body = e.configCall("POST", "/v1/config/plan", admin,
		`{"version": 1, "agents": {"x": {"grants": []}, "x": {"grants": ["search_documents"]}}}`, nil)
	if status != 400 || body["path"] != "agents.x" || body["errors"].([]any)[0].(map[string]any)["code"] != "duplicate_field" {
		t.Fatalf("duplicate key: %d %v", status, body)
	}
	// Up to 1 MiB of unknown keys gets a short answer, not one problem each.
	var junk strings.Builder
	junk.WriteString(`{"version": 1`)
	for i := 0; junk.Len() < 1<<20-32; i++ {
		fmt.Fprintf(&junk, `,"%d":0`, i)
	}
	junk.WriteString(`}`)
	status, body = e.configCall("POST", "/v1/config/plan", e.roleToken(e.tenantA, "demo"), junk.String(), nil)
	if raw, _ := json.Marshal(body); status != 400 || len(body["errors"].([]any)) != 51 || len(raw) > 32<<10 {
		t.Fatalf("1 MiB of unknown keys: %d, %d problems, %d bytes", status, len(body["errors"].([]any)), len(raw))
	}
	big := `{"version": 1, "agents": {}, "x": "` + strings.Repeat("a", 1<<20) + `"}`
	if status, body := e.configCall("POST", "/v1/config/plan", admin, big, nil); status != 413 || body["code"] != "manifest_too_large" {
		t.Fatalf("1 MiB: %d %v", status, body)
	}
	if status, body := e.configCall("POST", "/v1/config/plan?prune=maybe", admin, `{"version": 1}`, nil); status != 400 || body["path"] != "prune" {
		t.Fatalf("prune=maybe: %d %v", status, body)
	}
}

// Apply is one transaction: when the second create hits the workspace's
// agent cap, the first is rolled back too.
func TestConfigApplyIsAllOrNothing(t *testing.T) {
	e := newEnvWith(t, generous, time.Hour, func(g *server.Governance) { g.Agents.MaxAgents = 1 })
	m := manifestDoc{"version": 1, "agents": map[string]any{
		"one": map[string]any{"grants": []string{}}, "two": map[string]any{"grants": []string{}},
	}, "policies": []any{map[string]any{"tool": resetTool, "mode": "deny"}}}
	plan := e.plan(e.tenantA, m, "")
	if len(plan["warnings"].([]any)) != 1 {
		t.Fatalf("the plan warns about the cap: %v", plan)
	}
	status, body := e.configCall("POST", "/v1/config/apply", e.humanToken(e.tenantA, "conduit-api"), m, nil)
	if status != http.StatusConflict || body["code"] != "agent_limit" || body["path"] != "agents.two" {
		t.Fatalf("over the cap: %d %v", status, body)
	}
	if n := len(e.agentsByName(e.tenantA)); n != 0 || e.adminEvents(e.tenantA) != 0 || len(e.policiesByKey(e.tenantA)) != 0 {
		t.Fatalf("a failed apply left %d agents and %d events", n, e.adminEvents(e.tenantA))
	}
}

// "Stop managing in code": the marker goes, the resource stays, and the
// change is in the admin log. A second time is a 409.
func TestConfigStopManaging(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.humanToken(e.tenantA, "conduit-api")
	e.apply(e.tenantA, helpdesk, "")
	agent := e.agentsByName(e.tenantA)["Triage bot"]
	id := agent["id"].(string)
	status, body := e.do("DELETE", "/v1/agents/"+id+"/managed", admin, nil)
	if status != 200 || body["agent"].(map[string]any)["managed"] != nil || body["agent"].(map[string]any)["id"] != id {
		t.Fatalf("unmanage agent: %d %v", status, body)
	}
	if status, body := e.do("DELETE", "/v1/agents/"+id+"/managed", admin, nil); status != 409 || body["code"] != "not_managed" {
		t.Fatalf("again: %d %v", status, body)
	}
	pol := e.policiesByKey(e.tenantA)[resetTool]
	status, body = e.do("DELETE", "/v1/policies/"+pol["id"].(string)+"/managed", admin, nil)
	if status != 200 || body["policy"].(map[string]any)["managed"] != nil {
		t.Fatalf("unmanage policy: %d %v", status, body)
	}
	acts := e.actions(e.tenantA)
	if acts[adminlog.AgentUnmanage] != 1 || acts[adminlog.PolicyUnmanage] != 1 {
		t.Fatalf("admin log: %v", acts)
	}
	// The file still names it: the next plan adopts it back by name.
	got := changes(e.plan(e.tenantA, helpdesk, ""))
	if got["agent:triage-bot"]["action"] != "adopt" || got["agent:triage-bot"]["id"] != id || got["policy:"+resetTool]["action"] != "adopt" {
		t.Fatalf("after unmanaging: %v", got)
	}
}

// Two repositories manage one workspace. Prune from one revokes and deletes
// only what that file applied; the other team's agents and policies keep
// working, and the plan says it left them alone.
func TestConfigPruneLeavesAnotherFilesResources(t *testing.T) {
	e := newEnv(t, generous)
	teamA := manifestDoc{"version": 1,
		"source":   map[string]any{"repo": "github.com/acme/team-a", "path": "conduit.yaml", "commit": "aaaaaaa"},
		"agents":   map[string]any{"a-bot": map[string]any{"grants": []string{"search_documents"}}},
		"policies": []any{map[string]any{"tool": "lookup_user", "agent": "a-bot", "mode": "allow"}},
	}
	created := e.apply(e.tenantA, teamA, "")["credentials"].(map[string]any)["a-bot"].(map[string]any)
	teamB := func(agents map[string]any) manifestDoc {
		return manifestDoc{"version": 1,
			"source": map[string]any{"repo": "github.com/acme/team-b", "path": "conduit.yaml", "commit": "bbbbbbb"},
			"agents": agents}
	}
	b := teamB(map[string]any{"b-bot": map[string]any{"grants": []string{}}})

	plan := e.plan(e.tenantA, b, "?prune=true")
	if s := summary(plan); s["create"] != 1 || s["delete"] != 0 {
		t.Fatalf("team B's plan: %v", plan)
	}
	warnings, _ := json.Marshal(plan["warnings"])
	if !strings.Contains(string(warnings), "Managed by another file, so prune leaves them alone: agent a-bot (github.com/acme/team-a conduit.yaml) and policy lookup_user@a-bot") {
		t.Fatalf("warnings: %s", warnings)
	}
	body := e.apply(e.tenantA, b, "?prune=true")
	if s := summary(body); s["delete"] != 0 {
		t.Fatalf("team B's apply: %v", s)
	}
	if a := e.agentsByName(e.tenantA)["a-bot"]; a == nil || e.policiesByKey(e.tenantA)["lookup_user@a-bot"] == nil {
		t.Fatal("team B's prune removed team A's agent or policy")
	}
	if status := tokenStatus(t, e.url, created["client_id"].(string), created["client_secret"].(string)); status != 200 {
		t.Fatalf("team A's agent still gets tokens: %d", status)
	}

	// Team B drops its own agent: that one is revoked, team A's is not.
	body = e.apply(e.tenantA, teamB(map[string]any{}), "?prune=true")
	if got := changes(body); summary(body)["delete"] != 1 || got["agent:b-bot"]["action"] != "delete" {
		t.Fatalf("team B prunes its own: %v", body)
	}
	if agents := e.agentsByName(e.tenantA); agents["b-bot"] != nil || agents["a-bot"] == nil {
		t.Fatalf("after team B's prune: %v", agents)
	}
}

// A managed agent revoked in the dashboard: its policy rows stay but decide
// nothing. The next apply of the same file says it creates the agent again,
// creates its policy anew, and from then on plans clean: no orphan warning,
// no key twice.
// A file keeps the adopt export wrote. Revoking that agent in the dashboard
// later makes its key create a new one, as any revoked key does, and leaves
// the rest of the file to plan and apply as before.
func TestConfigAdoptedAgentRevokedLater(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.humanToken(e.tenantA, "conduit-api")
	for range 2 {
		e.create(e.tenantA, map[string]any{"name": "Twin", "grants": []string{}})
	}
	_, exported := e.do("GET", "/v1/config/export", admin, nil)
	raw, _ := json.Marshal(exported)
	e.apply(e.tenantA, string(raw), "")
	twin, _ := exported["agents"].(map[string]any)["twin"].(map[string]any)
	id, _ := twin["adopt"].(string)
	if status, body := e.do("POST", "/v1/agents/"+id+"/revoke", admin, nil); status != 200 {
		t.Fatalf("revoke: %d %v", status, body)
	}

	spent := "adopt names agent " + id + ", which this key managed until it was revoked"
	plan := e.plan(e.tenantA, string(raw), "")
	got := changes(plan)
	notes, _ := json.Marshal(got["agent:twin"]["notes"])
	if got["agent:twin"]["action"] != "create" || !strings.Contains(string(notes), spent) ||
		got["agent:twin-2"]["action"] != "noop" {
		t.Fatalf("plan after the revoke: %v", got)
	}
	if w := plan["warnings"].([]any); len(w) != 1 || !strings.HasPrefix(w[0].(string), "Agent twin was revoked in this workspace") {
		t.Fatalf("warnings: %v", w)
	}
	e.apply(e.tenantA, string(raw), "")
	again := changes(e.plan(e.tenantA, string(raw), ""))
	notes, _ = json.Marshal(again["agent:twin"]["notes"])
	if again["agent:twin"]["action"] != "noop" || again["agent:twin"]["id"] == id || !strings.Contains(string(notes), spent) ||
		again["agent:twin-2"]["action"] != "noop" {
		t.Fatalf("plan after applying: %v", again)
	}
}

func TestConfigAfterADashboardRevoke(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.humanToken(e.tenantA, "conduit-api")
	m := manifestDoc{"version": 1,
		"agents": map[string]any{"k": map[string]any{"grants": []string{}}},
		"policies": []any{map[string]any{"tool": "lookup_user", "agent": "k", "mode": "deny"},
			map[string]any{"tool": resetTool, "mode": "hold"}},
	}
	e.apply(e.tenantA, m, "")
	id := e.agentsByName(e.tenantA)["k"]["id"].(string)
	if status, body := e.do("POST", "/v1/agents/"+id+"/revoke", admin, nil); status != 200 {
		t.Fatalf("revoke: %d %v", status, body)
	}

	plan := e.plan(e.tenantA, m, "")
	got := changes(plan)
	notes, _ := json.Marshal(got["agent:k"]["notes"])
	if got["agent:k"]["action"] != "create" || !strings.Contains(string(notes), "An agent with this key was revoked here on") ||
		got["policy:lookup_user@k"]["action"] != "create" || got["policy:"+resetTool]["action"] != "noop" {
		t.Fatalf("plan after the revoke: %v", got)
	}
	if w := plan["warnings"].([]any); len(w) != 1 || !strings.HasPrefix(w[0].(string), "Agent k was revoked in this workspace") {
		t.Fatalf("warnings: %v", w)
	}
	e.apply(e.tenantA, m, "")
	for _, query := range []string{"", "?prune=true"} {
		plan = e.plan(e.tenantA, m, query)
		seen := map[string]bool{}
		for _, raw := range plan["changes"].([]any) {
			c := raw.(map[string]any)
			key := c["kind"].(string) + ":" + c["key"].(string)
			if seen[key] || c["action"] != "noop" {
				t.Fatalf("plan%s after re-applying: %v", query, plan["changes"])
			}
			seen[key] = true
		}
		if w := plan["warnings"].([]any); len(w) != 0 {
			t.Fatalf("plan%s warns: %v", query, w)
		}
	}
	// The export (and so the dashboard's file) agrees: one rule for k.
	_, exported := e.do("GET", "/v1/config/export", admin, nil)
	if n := len(exported["policies"].([]any)); n != 2 {
		t.Fatalf("export policies: %v", exported["policies"])
	}
}

// An export of a workspace with drift plans as adopt with no field changes,
// never update, and applying it clears the drift.
func TestConfigExportOfADriftedWorkspace(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.humanToken(e.tenantA, "conduit-api")
	e.apply(e.tenantA, helpdesk, "")
	id := e.agentsByName(e.tenantA)["Triage bot"]["id"].(string)
	if status, body := e.do("PATCH", "/v1/agents/"+id, admin, map[string]any{"description": "Edited here."}); status != 200 {
		t.Fatalf("dashboard edit: %d %v", status, body)
	}
	_, exported := e.do("GET", "/v1/config/export", admin, nil)
	raw, _ := json.Marshal(exported)
	plan := e.plan(e.tenantA, string(raw), "")
	c := changes(plan)["agent:triage-bot"]
	if c["action"] != "adopt" || len(c["fields"].([]any)) != 0 || summary(plan)["update"] != 0 || summary(plan)["create"] != 0 {
		t.Fatalf("plan of the export: %v", plan)
	}
	status, body := e.configCall("POST", "/v1/config/apply", admin, string(raw), nil)
	if status != 200 || summary(body)["adopt"] != 1 {
		t.Fatalf("apply the export: %d %v", status, body)
	}
	if a := e.agentsByName(e.tenantA)["Triage bot"]; len(drift(t, a)) != 0 || a["description"] != "Edited here." {
		t.Fatalf("the file took the dashboard's value: %v", a)
	}
}

// Apply locks only the rows it changes, and hashes new agents' secrets
// before it locks anything, so live agents keep getting tokens (which write
// agents.last_token_at) while it runs. A key without days lasts MCP_KEY_TTL
// exactly, even when that is hours.
func TestConfigApplyLocksOnlyWhatItChanges(t *testing.T) {
	e := newEnv(t, generous)
	ctx := context.Background()
	_, live := e.create(e.tenantA, map[string]any{"name": "Live agent", "grants": []string{}})
	liveID := live["agent"].(map[string]any)["id"].(string)
	e.apply(e.tenantA, manifestDoc{"version": 1, "agents": map[string]any{"edit-me": map[string]any{"grants": []string{}}}}, "")
	editID := e.agentsByName(e.tenantA)["edit-me"]["id"].(string)

	// lockFree reports whether an agent's row can be locked right now.
	lockFree := func(id string) error {
		return pgx.BeginFunc(ctx, e.st.Pool(), func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `SELECT 1 FROM agents WHERE id = $1 FOR UPDATE NOWAIT`, id)
			return err
		})
	}
	var secretsWhileLocked []error
	inside, release := make(chan struct{}), make(chan struct{})
	ap := &cfgcode.Applier{Store: e.st, Policies: e.policies,
		NewSecret: func(context.Context) (string, string, string, string, error) {
			secretsWhileLocked = append(secretsWhileLocked, lockFree(editID))
			clientID, secret, err := auth.NewClientCredentials()
			if err != nil {
				return "", "", "", "", err
			}
			hash, alg, err := (*auth.SecretHasher)(nil).Hash(secret)
			return clientID, secret, hash, alg, err
		},
		Now: func() time.Time {
			close(inside)
			<-release
			return time.Now()
		},
	}
	rules := cfgcode.Rules{
		CleanText:   func(v string, _ int, _ string) (string, error) { return strings.TrimSpace(v), nil },
		CleanGroups: func(g []string) ([]string, error) { return g, nil },
		CleanTools:  func(t []string) ([]string, error) { return t, nil },
		Preset:      func(string) ([]string, bool) { return nil, false },
		Tools:       map[string]cfgcode.Tool{"search_documents": {Policy: true}},
		MCPKeyTTL:   12 * time.Hour,
	}
	d, err := cfgcode.Decode([]byte(`{"version": 1, "agents": {
		"edit-me": {"grants": ["search_documents"]},
		"fresh": {"grants": [], "mcp_key": {}}},
		"policies": [{"tool": "search_documents", "agent": "fresh", "mode": "deny"}]}`), rules)
	if err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		res *cfgcode.Result
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := ap.Apply(ctx, e.tenantA, d, cfgcode.Options{By: adminlog.Actor{ID: "user_it"}, Rules: rules})
		done <- outcome{res, err}
	}()
	select {
	case <-inside:
	case out := <-done:
		t.Fatalf("apply ended early: %+v", out)
	}
	// Inside the apply's transaction: the agent it changes is locked, the
	// live agent is not, and a token's bookkeeping write goes straight through.
	var pgErr *pgconn.PgError
	if err := lockFree(editID); !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Errorf("the agent the apply changes is not locked: %v", err)
	}
	if err := lockFree(liveID); err != nil {
		t.Errorf("the live agent is locked by the apply: %v", err)
	}
	err = pgx.BeginFunc(ctx, e.st.Pool(), func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '500ms'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agents SET last_token_at = now() WHERE id = $1`, liveID)
		return err
	})
	if err != nil {
		t.Errorf("a token's last_token_at write during an apply: %v", err)
	}
	close(release)
	out := <-done
	if out.err != nil || out.res.Summary.Create != 2 || out.res.Summary.Update != 1 {
		t.Fatalf("apply: %+v %v", out.res, out.err)
	}
	// One secret, for the one new agent (the new policy needs none), and
	// hashed while nothing was locked.
	if len(secretsWhileLocked) != 1 || secretsWhileLocked[0] != nil {
		t.Fatalf("secrets hashed: %v (nil: nothing was locked)", secretsWhileLocked)
	}
	var lifetime time.Duration
	if err := e.st.Pool().QueryRow(ctx, `SELECT EXTRACT(EPOCH FROM expires_at - created_at)::bigint * 1000000000
		FROM agent_mcp_keys WHERE agent_id = $1::uuid`, out.res.Created[0].AgentID).Scan(&lifetime); err != nil {
		t.Fatal(err)
	}
	if lifetime < 12*time.Hour-time.Minute || lifetime > 12*time.Hour+time.Minute {
		t.Fatalf("an MCP key with MCP_KEY_TTL=12h lasts %v", lifetime)
	}
}
