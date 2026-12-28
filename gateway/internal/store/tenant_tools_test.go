package store

import (
	"context"
	"errors"
	"testing"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/testdb"
)

// Importing and granting a workspace's own tool needs only the runtime
// grants, and the gateway still can't touch a built-in one (migration 00230).
func TestGrantWorkspaceToolsAsTheGatewayLogin(t *testing.T) {
	owner := testdb.Open(t)
	gw := &Store{pool: loginPool(t, owner, "conduit_gateway")}
	ctx := context.Background()
	mine, other := testdb.Tenant(t, owner, "tools_a"), testdb.Tenant(t, owner, "tools_b")
	for tenant, name := range map[string]string{mine: "gh__mine", other: "gh__other"} {
		// As the gateway: it imports workspaces' tools itself.
		if _, err := gw.pool.Exec(ctx, `WITH u AS (
				INSERT INTO mcp_upstreams (tenant_id, slug, name, url, auth_kind, created_by)
				VALUES ($1, 'gh', 'x', 'https://x.example', 'none', 't') RETURNING id)
			INSERT INTO tools (tenant_id, kind, name, upstream_name, description, input_schema, risk, spec_hash, upstream_id)
			SELECT $1, 'mcp', $2, 'x', 'd', '{}', 'low', repeat('a', 64), id FROM u`, tenant, name); err != nil {
			t.Fatal(err)
		}
	}
	by := adminlog.Actor{ID: "user_1"}
	a, err := gw.CreateAgentWith(ctx, mine, NewAgent{Name: "a", ClientID: "cid_" + mine, SecretHash: "h", Grants: []string{"gh__mine"}}, by)
	if err != nil {
		t.Fatalf("create with a workspace tool: %v", err)
	}
	if ok, err := gw.HasGrant(ctx, mine, a.ID, "gh__mine"); err != nil || !ok {
		t.Fatalf("grant: %v %v", ok, err)
	}
	if _, err := gw.CreateGrant(ctx, mine, a.ID, "gh__mine", by); err != nil {
		t.Fatalf("grant twice: %v", err)
	}
	if _, err := gw.CreateGrant(ctx, mine, a.ID, "gh__other", by); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another workspace's tool: %v", err)
	}
	var unknown UnknownToolError
	if _, _, err := gw.SetGrants(ctx, mine, a.ID, []string{"gh__other"}, by); !errors.As(err, &unknown) {
		t.Fatalf("another workspace's tool in a set: %v", err)
	}
	wantDenied(t, gw.pool, "INSERT tools", `INSERT INTO tools (name, description, input_schema, risk) VALUES ('x', 'd', '{}', 'low')`)
	wantDenied(t, gw.pool, "lower a tool's risk", `UPDATE tools SET risk = 'low' WHERE name = 'reset_password'`)
	wantDenied(t, gw.pool, "DELETE a built-in tool", `DELETE FROM tools WHERE name = 'reset_password'`)
	wantDenied(t, gw.pool, "move a server to another workspace", `UPDATE mcp_upstreams SET tenant_id = $1`, other)
	if _, err := gw.pool.Exec(ctx, `UPDATE tools SET risk = 'high' WHERE tenant_id = $1`, mine); err != nil {
		t.Fatalf("change a workspace's tool: %v", err)
	}
}
