package approvals_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/pipeline"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

// The tool changes in the gap between the approval's commit and the run: the
// decision stands, the tool doesn't run, and the agent is told why.
func TestToolChangedBetweenApprovalAndRun(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	st, err := store.New(ctx, f.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	exec := func(sql string) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, sql, f.tenant); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO tenants (id, name) VALUES ($1, $1)`)
	t.Cleanup(func() { _, _ = f.pool.Exec(context.Background(), `DELETE FROM tenants WHERE id = $1`, f.tenant) })
	exec(`INSERT INTO mcp_upstreams (tenant_id, slug, name, url, auth_kind, created_by) VALUES ($1, 'gh', 'x', 'https://x.example', 'none', 't')`)
	exec(`INSERT INTO tools (tenant_id, kind, name, upstream_name, description, input_schema, risk, spec_hash, upstream_id)
		SELECT $1, 'mcp', 'gh__write', 'write', 'd', '{}', 'high', repeat('a', 64), id FROM mcp_upstreams WHERE tenant_id = $1`)
	if _, err := f.pool.Exec(ctx, `INSERT INTO grants (tenant_id, agent_id, tool_name, created_by)
		VALUES ($1, $2, 'gh__write', 'test')`, f.tenant, f.agent); err != nil {
		t.Fatal(err)
	}
	builtins, err := tools.NewRegistry(nil, nil, quiet)
	if err != nil {
		t.Fatal(err)
	}
	bind := func(store.Tool) tools.Func {
		return func(context.Context, retrieval.Scope, json.RawMessage) (any, error) {
			f.runs.Add(1)
			return "wrote", nil
		}
	}
	// A long cache: the check must not depend on it noticing the change.
	catalog := tools.NewCatalog(builtins, st, bind, time.Hour, quiet)
	svc := approvals.New(f.pool, catalog, st, time.Hour, quiet)
	entry, ok, err := catalog.Lookup(ctx, f.tenant, "gh__write")
	if err != nil || !ok {
		t.Fatalf("lookup: %v %v", ok, err)
	}
	h, err := svc.Hold(ctx, pipeline.HoldRequest{Tenant: f.tenant, AgentID: f.agent, Tool: "gh__write", SpecHash: entry.LiveHash})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetBeforeExecute(func() {
		exec(`UPDATE tools SET review_state = 'changed', pending_spec = jsonb_build_object('spec_hash', repeat('b', 64)) WHERE tenant_id = $1`)
	})
	c, err := svc.Decide(ctx, f.tenant, h.CallID, true, approvals.Decider{ID: "u1"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != approvals.StatusApproved || c.Error == nil || *c.Error != approvals.CodeToolChanged || f.runs.Load() != 0 {
		t.Fatalf("after the change: %s, error %v, ran %d times", c.Status, c.Error, f.runs.Load())
	}
	if v := f.status(t, f.agent, h.CallID); !v.Final || v.ErrorDetail == nil {
		t.Fatalf("what the agent sees: %+v", v)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE tool_calls SET tool_spec_hash = repeat('c', 64) WHERE id = $1::uuid`, h.CallID); err == nil {
		t.Fatal("the held definition can be rewritten")
	}
}
