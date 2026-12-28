package store

import (
	"context"
	"errors"
	"testing"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/testdb"
)

// Granting a workspace's own tool needs only the runtime grants, and the
// gateway can't write the tools table itself (migration 00220).
func TestGrantWorkspaceToolsAsTheGatewayLogin(t *testing.T) {
	owner := testdb.Open(t)
	gw := &Store{pool: loginPool(t, owner, "conduit_gateway")}
	ctx := context.Background()
	mine, other := testdb.Tenant(t, owner, "tools_a"), testdb.Tenant(t, owner, "tools_b")
	for tenant, name := range map[string]string{mine: "gh__mine", other: "gh__other"} {
		if _, err := owner.Exec(ctx, `INSERT INTO tools (tenant_id, kind, name, upstream_name, description, input_schema, risk, spec_hash)
			VALUES ($1, 'mcp', $2, 'x', 'd', '{}', 'low', repeat('a', 64))`, tenant, name); err != nil {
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
	wantDenied(t, gw.pool, "DELETE tools", `DELETE FROM tools WHERE tenant_id = $1`, mine)
}
