package server_test

// Tools a workspace owns (migration 00220): seen, granted, governed and run
// only in that workspace, and never on a definition nobody approved.

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

// bindTestTool stands in for the MCP upstream client: it says which
// workspace's definition ran, and for whom.
func bindTestTool(t store.Tool) tools.Func {
	return func(_ context.Context, scope retrieval.Scope, _ json.RawMessage) (any, error) {
		return map[string]any{"ran": t.UpstreamName, "tenant": scope.Tenant}, nil
	}
}

const ghSearch = "github__search"

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.st.Pool().Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatal(err)
	}
	// As a write through the gateway does.
	e.catalog.Invalidate(e.tenantA)
	e.catalog.Invalidate(e.tenantB)
}

func (e *env) addTool(tenant, name, upstream, risk, state string) {
	e.t.Helper()
	e.exec(`INSERT INTO mcp_upstreams (tenant_id, slug, name, url, auth_kind, created_by)
		VALUES ($1, split_part($2, '__', 1), 'x', 'https://x.example', 'none', 't') ON CONFLICT DO NOTHING`, tenant, name)
	e.exec(`INSERT INTO tools (tenant_id, kind, name, upstream_name, description, input_schema, risk, spec_hash, review_state, upstream_id)
		SELECT $1, 'mcp', $2, $3, 'Search of ' || $1, '{"type":"object"}', $4, repeat('a', 64), $5, id
		FROM mcp_upstreams WHERE tenant_id = $1 AND slug = split_part($2, '__', 1)`,
		tenant, name, upstream, risk, state)
}

// changeTool is what an import does when the upstream's definition changed.
func (e *env) changeTool(tenant, name, digit string) {
	e.t.Helper()
	e.exec(`UPDATE tools SET review_state = 'changed', pending_spec = jsonb_build_object('spec_hash', repeat($3, 64))
		WHERE tenant_id = $1 AND name = $2`, tenant, name, digit)
}

func (e *env) toolNames(tenant string) []string {
	e.t.Helper()
	_, body := e.do("GET", "/v1/tools", e.humanToken(tenant, "conduit-api"), nil)
	out := []string{}
	for _, row := range body["tools"].([]any) {
		out = append(out, row.(map[string]any)["name"].(string))
	}
	return out
}

func TestWorkspaceToolsStayInTheirWorkspace(t *testing.T) {
	e := newEnv(t, generous)
	e.addTool(e.tenantA, ghSearch, "search-a", "low", "ok")
	e.addTool(e.tenantB, ghSearch, "search-b", "low", "ok")
	e.addTool(e.tenantB, "github__private", "private", "low", "ok")

	for tenant, upstream := range map[string]string{e.tenantA: "search-a", e.tenantB: "search-b"} {
		cs := e.session(e.agentToken(e.createAgent(tenant, ghSearch)))
		code, got := callTool(t, cs, ghSearch, map[string]any{}, "")
		if code != "ALLOWED" || got["ran"] != upstream || got["tenant"] != tenant {
			t.Fatalf("%s: %s %v", tenant, code, got)
		}
		listed, err := cs.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tl := range listed.Tools {
			if tl.Name == ghSearch && tl.Description != "Search of "+tenant {
				t.Fatalf("%s is offered %q", tenant, tl.Description)
			}
		}
	}

	// B's other tool doesn't exist for A, on any route that names a tool.
	const private = "github__private"
	if slices.Contains(e.toolNames(e.tenantA), private) || !slices.Contains(e.toolNames(e.tenantB), private) {
		t.Fatal("GET /v1/tools crosses workspaces")
	}
	human := e.humanToken(e.tenantA, "conduit-api")
	agent := e.createAgent(e.tenantA)
	for what, r := range map[string]struct {
		method, path string
		body         any
		want         int
	}{
		"one grant":  {"POST", "/v1/grants", map[string]string{"agent_id": agent.id, "tool": private}, http.StatusNotFound},
		"grant set":  {"PUT", "/v1/agents/" + agent.id + "/grants", map[string]any{"tools": []string{private}}, http.StatusBadRequest},
		"new agent":  {"POST", "/v1/agents", map[string]any{"name": "x", "grants": []string{private}}, http.StatusBadRequest},
		"a policy":   {"PUT", "/v1/policies", map[string]any{"tool": private, "mode": "allow"}, http.StatusNotFound},
		"in a batch": {"POST", "/v1/grants/batch", map[string]any{"changes": []map[string]any{{"agent_id": agent.id, "tool": private, "grant": true}}}, http.StatusBadRequest},
		"in a file": {"POST", "/v1/config/plan", map[string]any{"version": 1, "agents": map[string]any{
			"x": map[string]any{"name": "x", "grants": []string{private}}}}, http.StatusBadRequest},
	} {
		if status, body := e.do(r.method, r.path, human, r.body); status != r.want {
			t.Errorf("%s: %d %v, want %d", what, status, body, r.want)
		}
	}
	// Even a grant row that shouldn't be there reaches nothing.
	e.exec(`INSERT INTO grants (tenant_id, agent_id, tool_name, created_by) VALUES ($1, $2::uuid, $3, 'test')`, e.tenantA, agent.id, private)
	if code, _ := callTool(t, e.session(e.agentToken(agent)), private, map[string]any{}, ""); code != "DENIED" {
		t.Fatalf("stray grant: %s", code)
	}
}

func TestUnreviewedAndRemovedTools(t *testing.T) {
	e := newEnv(t, generous)
	e.addTool(e.tenantA, "gh__new", "new", "low", "new")
	e.addTool(e.tenantA, "gh__ok", "ok", "low", "ok")
	cs := e.session(e.agentToken(e.createAgent(e.tenantA, "gh__new", "gh__ok")))
	if code, _ := callTool(t, cs, "gh__new", map[string]any{}, ""); code != "PENDING_APPROVAL" {
		t.Fatalf("a tool nobody reviewed: %s", code)
	}
	if code, _ := callTool(t, cs, "gh__ok", map[string]any{}, ""); code != "ALLOWED" {
		t.Fatalf("a reviewed read-only tool: %s", code)
	}
	e.exec(`UPDATE tools SET review_state = 'removed' WHERE tenant_id = $1 AND name = 'gh__ok'`, e.tenantA)
	if code, _ := callTool(t, cs, "gh__ok", map[string]any{}, ""); code != "DENIED" {
		t.Fatalf("a removed tool: %s", code)
	}

	_, body := e.do("GET", "/v1/tools", e.humanToken(e.tenantA, "conduit-api"), nil)
	for _, row := range body["tools"].([]any) {
		r := row.(map[string]any)
		switch r["name"] {
		case "gh__new":
			if r["risk"] != "low" || r["effective_risk"] != "high" || r["server"] != "gh" || r["kind"] != "mcp" || r["available"] != true {
				t.Errorf("gh__new: %v", r)
			}
		case "gh__ok":
			if r["available"] != false {
				t.Errorf("removed tool: %v", r)
			}
		case "search_documents":
			if r["server"] != nil || r["kind"] != "builtin" || r["effective_risk"] != "low" {
				t.Errorf("built-in: %v", r)
			}
		}
	}
}

func TestApprovalIsForTheDefinitionThatWasHeld(t *testing.T) {
	e := newEnv(t, generous)
	e.addTool(e.tenantA, "gh__write", "write", "high", "ok")
	cs := e.session(e.agentToken(e.createAgent(e.tenantA, "gh__write")))
	ask := func() string {
		code, p := callTool(t, cs, "gh__write", map[string]any{}, "")
		if code != "PENDING_APPROVAL" {
			t.Fatalf("gh__write: %s %v", code, p)
		}
		return p["call_id"].(string)
	}
	before := ask()
	if again := ask(); again != before {
		t.Fatal("the same call must keep its call_id")
	}
	e.changeTool(e.tenantA, "gh__write", "b")
	if status, body := e.decide(e.tenantA, before, "approve", nil); status != http.StatusConflict || body["code"] != "TOOL_CHANGED" ||
		body["approval"].(map[string]any)["status"] != "pending" {
		t.Fatalf("approve after the change: %d %v", status, body)
	}
	// The agent isn't stuck with the call that can't be approved.
	after := ask()
	if after == before {
		t.Fatal("a call to the new definition is a new call")
	}
	status, body := e.decide(e.tenantA, after, "approve", nil)
	if status != http.StatusOK || body["approval"].(map[string]any)["error"] != nil {
		t.Fatalf("approve the new call: %d %v", status, body)
	}
	if status, _ := e.decide(e.tenantA, before, "reject", nil); status != http.StatusOK {
		t.Fatalf("reject the old call: %d", status)
	}
}

func TestToolNamesCannotShadow(t *testing.T) {
	e := newEnv(t, generous)
	for what, sql := range map[string]string{
		"a workspace tool named like a built-in": `INSERT INTO tools (tenant_id, kind, name, upstream_name, description, input_schema, risk, spec_hash)
			VALUES ($1, 'mcp', 'search_documents', 'x', 'd', '{}', 'low', repeat('a', 64))`,
		"a global tool named like a workspace's": `INSERT INTO tools (name, description, input_schema, risk) SELECT 'gh__x', $1, '{}', 'low'`,
	} {
		if _, err := e.st.Pool().Exec(context.Background(), sql, e.tenantA); err == nil || !strings.Contains(err.Error(), "tools_name_owner") {
			t.Errorf("%s: %v", what, err)
		}
	}
}
