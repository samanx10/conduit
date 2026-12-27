package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/testdb"
)

// Config as code as the gateway login (00210): an apply locks and marks
// agents and policies with exactly the runtime grants, a key is unique among
// active agents only, and a dashboard edit shows as drift.
func TestManagedAgentsAsTheGatewayLogin(t *testing.T) {
	owner := testdb.Open(t)
	gw := &Store{pool: loginPool(t, owner, "conduit_gateway")}
	ctx := context.Background()
	tenant := testdb.Tenant(t, owner, "managed")
	by := adminlog.Actor{ID: "user_1"}

	newAgent := func(name string) Agent {
		a, err := gw.CreateAgentWith(ctx, tenant, NewAgent{Name: name, ClientID: "cid_" + name + "_" + tenant,
			SecretHash: "h", Grants: []string{"search_documents"}}, by)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return a
	}
	first, second := newAgent("first"), newAgent("second")
	spec, _ := json.Marshal(first.Spec())
	marker := Marker{Key: "triage", AppliedAt: time.Now().UTC(), AppliedBy: "user_1", Spec: spec}
	mark := func(id string) error {
		return pgx.BeginFunc(ctx, gw.pool, func(tx pgx.Tx) error {
			if err := LockConfig(ctx, tx, tenant); err != nil {
				return err
			}
			if _, err := gw.ActiveAgentsIn(ctx, tx, tenant); err != nil {
				return err
			}
			if err := gw.LockAgentsTx(ctx, tx, tenant, []string{id}); err != nil {
				return err
			}
			return gw.MarkAgentTx(ctx, tx, tenant, id, marker)
		})
	}
	if err := mark(first.ID); err != nil {
		t.Fatalf("mark as the gateway login: %v", err)
	}
	var pgErr *pgconn.PgError
	if err := mark(second.ID); !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("a second active agent with the key: %v", err)
	}

	agents, err := gw.ActiveAgents(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	var got Agent
	for _, a := range agents {
		if a.ID == first.ID {
			got = a
		}
	}
	if got.ConfigKey != "triage" || got.Managed == nil || got.Managed.Key != "triage" || len(got.Managed.Drift) != 0 {
		t.Fatalf("managed agent: %+v %+v", got, got.Managed)
	}
	groups := []string{"hr"}
	if _, err := gw.UpdateAgent(ctx, tenant, first.ID, AgentPatch{Groups: &groups}, by); err != nil {
		t.Fatal(err)
	}
	after, err := gw.Agents(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range after {
		if a.ID == first.ID && (a.Managed == nil || strings.Join(a.Managed.Drift, ",") != "groups") {
			t.Fatalf("a dashboard edit is drift: %+v", a.Managed)
		}
	}

	// Revoked, the agent frees its key for another.
	if _, err := gw.RevokeAgent(ctx, tenant, first.ID, by); err != nil {
		t.Fatal(err)
	}
	if err := mark(second.ID); err != nil {
		t.Fatalf("the key after a revoke: %v", err)
	}
	// ...and the plan can say a file brings it back.
	revoked, err := gw.RevokedKeysIn(ctx, gw.pool, tenant)
	if at, ok := revoked["triage"]; err != nil || !ok || time.Since(at) > time.Minute || len(revoked) != 1 {
		t.Fatalf("revoked keys: %v %v", revoked, err)
	}
	// ...and that an adopt naming the revoked agent was this key's.
	keys, err := gw.RevokedAgentKeysIn(ctx, gw.pool, tenant, []string{first.ID, second.ID})
	if err != nil || len(keys) != 1 || keys[first.ID] != "triage" {
		t.Fatalf("revoked agent keys: %v %v", keys, err)
	}
	if keys, err := gw.RevokedAgentKeysIn(ctx, gw.pool, "tenant-other", []string{first.ID}); err != nil || len(keys) != 0 {
		t.Fatalf("revoked agent keys of another workspace: %v %v", keys, err)
	}
	a, err := gw.UnmanageAgent(ctx, tenant, second.ID, by)
	if err != nil || a.Managed != nil || a.ConfigKey != "" {
		t.Fatalf("unmanage: %+v, %v", a, err)
	}
	if _, err := gw.UnmanageAgent(ctx, tenant, second.ID, by); !errors.Is(err, ErrNotManaged) {
		t.Fatalf("unmanage twice: %v", err)
	}
	events, err := adminlog.Recent(ctx, gw.pool, tenant, 20)
	if err != nil || events[0].Action != adminlog.AgentUnmanage || events[0].Detail["key"] != "triage" {
		t.Fatalf("agent.unmanage: %+v, %v", events, err)
	}

	// What an apply does to approval_policies, as the same login.
	err = pgx.BeginFunc(ctx, gw.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM approval_policies WHERE tenant_id = $1 AND id = ANY($2::uuid[]) ORDER BY id FOR UPDATE`,
			tenant, []string{"00000000-0000-0000-0000-000000000000"}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE approval_policies SET managed_by = NULL WHERE tenant_id = $1`, tenant)
		return err
	})
	if err != nil {
		t.Fatalf("policies as the gateway login: %v", err)
	}
	// The pair is kept together and the key is checked by the table too.
	wantCheck := func(what, sql string) {
		t.Helper()
		_, err := owner.Exec(ctx, sql, second.ID)
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Errorf("%s: want check_violation, got %v", what, err)
		}
	}
	wantCheck("key without marker", `UPDATE agents SET config_key = 'x' WHERE id = $1`)
	wantCheck("marker without key", `UPDATE agents SET managed_by = '{}' WHERE id = $1`)
	wantCheck("bad key", `UPDATE agents SET config_key = 'Not A Key', managed_by = '{}' WHERE id = $1`)
	wantCheck("marker not an object", `UPDATE agents SET config_key = 'k', managed_by = '[]' WHERE id = $1`)
}
