package adminlog_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/testdb"
)

var ann = adminlog.Actor{ID: "user_ann", Name: "Ann"}

func TestRecordRefusesMalformedEvents(t *testing.T) {
	good := ann.For("acme", adminlog.AgentCreate, adminlog.TargetAgent, "a1", nil)
	cases := map[string]func(e *adminlog.Event){
		"no tenant":      func(e *adminlog.Event) { e.Tenant = "" },
		"no actor":       func(e *adminlog.Event) { e.Actor = "" },
		"bare noun":      func(e *adminlog.Event) { e.Action = "agent" },
		"upper case":     func(e *adminlog.Event) { e.Action = "Agent.Create" },
		"bad target":     func(e *adminlog.Event) { e.TargetType = "agent id" },
		"huge detail":    func(e *adminlog.Event) { e.Detail = map[string]any{"x": strings.Repeat("a", adminlog.MaxDetailBytes)} },
		"not encodable":  func(e *adminlog.Event) { e.Detail = map[string]any{"f": func() {}} },
		"empty action":   func(e *adminlog.Event) { e.Action = "" },
		"trailing dot":   func(e *adminlog.Event) { e.Action = "agent." },
		"no target type": func(e *adminlog.Event) { e.TargetType = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			ev := good
			mutate(&ev)
			// A nil tx is never reached: validation fails first.
			if err := adminlog.Record(context.Background(), nil, ev); !errors.Is(err, adminlog.ErrInvalidEvent) {
				t.Fatalf("want ErrInvalidEvent, got %v", err)
			}
		})
	}
}

// The row commits or rolls back with the change it describes.
func TestRecordIsPartOfTheTransaction(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := testdb.Tenant(t, pool, "adminlog")

	rolledBack := errors.New("roll back")
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := adminlog.Record(ctx, tx, ann.For(tenant, adminlog.GrantAdd, adminlog.TargetAgent, "a1",
			map[string]any{"tool": "reset_password"})); err != nil {
			return err
		}
		return rolledBack
	})
	if !errors.Is(err, rolledBack) {
		t.Fatal(err)
	}
	if events, err := adminlog.Recent(ctx, pool, tenant, 10); err != nil || len(events) != 0 {
		t.Fatalf("rolled-back event kept: %v %v", events, err)
	}

	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return adminlog.Record(ctx, tx, ann.For(tenant, adminlog.GrantAdd, adminlog.TargetAgent, "a1",
			map[string]any{"tool": "reset_password"}))
	})
	if err != nil {
		t.Fatal(err)
	}
	events, err := adminlog.Recent(ctx, pool, tenant, 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("events %v %v", events, err)
	}
	e := events[0]
	if e.Actor != "user_ann" || e.ActorName != "Ann" || e.Action != "grant.add" || e.TargetType != "agent" ||
		e.TargetID != "a1" || e.Detail["tool"] != "reset_password" || e.CreatedAt.IsZero() {
		t.Fatalf("stored %+v", e)
	}

	// Append-only even for the table owner (the trigger, not only the grants).
	for what, sql := range map[string]string{
		"update": `UPDATE admin_events SET actor = 'mallory' WHERE id = $1`,
		"delete": `DELETE FROM admin_events WHERE id = $1`,
	} {
		_, err := pool.Exec(ctx, sql, e.ID)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Errorf("%s: want insufficient_privilege, got %v", what, err)
		}
	}
	// And the CHECK holds even if Go's validation is bypassed.
	if _, err := pool.Exec(ctx, `INSERT INTO admin_events (tenant_id, actor, action, target_type) VALUES ($1, 'u', 'nope', 'agent')`,
		tenant); err == nil {
		t.Error("malformed action accepted by the table")
	}
}
