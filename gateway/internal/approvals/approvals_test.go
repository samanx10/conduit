package approvals_test

// Against real Postgres; skipped without DATABASE_URL.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/audit"
	"github.com/samanx10/conduit/gateway/internal/pipeline"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type fixture struct {
	pool   *pgxpool.Pool
	svc    *approvals.Service
	tenant string
	agent  string
	runs   *atomic.Int32
}

func setup(t *testing.T) fixture {
	t.Helper()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL not set")
	}
	ctx := context.Background()
	st, err := store.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	all, err := st.Tools(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	var rows []store.Tool
	for _, r := range all {
		if r.Name == "reset_password" {
			rows = append(rows, r)
		}
	}
	runs := &atomic.Int32{}
	reg, err := tools.NewRegistry(rows, map[string]tools.Func{"reset_password": func(context.Context, retrieval.Scope, json.RawMessage) (any, error) {
		runs.Add(1)
		return "reset", nil
	}}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	f := fixture{pool: pool, svc: approvals.New(pool, reg, st, time.Hour, quiet), runs: runs,
		tenant: "fixgw_" + strconv.FormatInt(time.Now().UnixNano(), 36)}
	if err := pool.QueryRow(ctx, `
		INSERT INTO agents (tenant_id, name, client_id, secret_hash, created_by)
		VALUES ($1, 'test', $1 || '_client', 'x', 'test') RETURNING id`, f.tenant).Scan(&f.agent); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO grants (tenant_id, agent_id, tool_name, created_by)
		VALUES ($1, $2, 'reset_password', 'test')`, f.tenant, f.agent); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f fixture) hold(t *testing.T) pipeline.Hold {
	t.Helper()
	h, err := f.svc.Hold(context.Background(), pipeline.HoldRequest{Tenant: f.tenant, AgentID: f.agent,
		Tool: "reset_password", Args: json.RawMessage(`{"email":"finance-admin@acme.example","reason":"t"}`)})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// AP-2: held calls can't be wiped in one statement.
func TestTruncateToolCallsRefused(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `TRUNCATE tool_calls`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("TRUNCATE tool_calls: %v", err)
	}
}

// GW-4: a hold with no audit row is withdrawn; one an audit row links to is not.
func TestCancelHold(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	h := f.hold(t)
	if err := f.svc.CancelHold(ctx, f.tenant, h.CallID, "audit unavailable"); err != nil {
		t.Fatal(err)
	}
	c, err := f.svc.Get(ctx, f.tenant, h.CallID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != approvals.StatusExpired || c.Reason == nil || *c.Reason != "audit unavailable" {
		t.Fatalf("withdrawn call: %s %v", c.Status, c.Reason)
	}
	if _, err := f.svc.Decide(ctx, f.tenant, h.CallID, true, approvals.Decider{ID: "u1"}, ""); !errors.Is(err, approvals.ErrDecided) {
		t.Fatalf("approve withdrawn call: %v", err)
	}
	// The agent's retry gets a fresh hold.
	again := f.hold(t)
	if !again.Created || again.CallID == h.CallID {
		t.Fatalf("retry: %+v", again)
	}
	if err := f.svc.LinkAudit(ctx, f.tenant, again.CallID, 1); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.CancelHold(ctx, f.tenant, again.CallID, "audit unavailable"); err != nil {
		t.Fatal(err)
	}
	if c, _ := f.svc.Get(ctx, f.tenant, again.CallID); c.Status != approvals.StatusPending {
		t.Fatalf("linked call withdrawn: %s", c.Status)
	}
}

// AP-1: a revoke that commits while an approval is being decided wins; the
// call does not run.
func TestRevokeDuringApprovalWins(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	h := f.hold(t)
	revoke, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = revoke.Rollback(ctx) }()
	if _, err := revoke.Exec(ctx, `UPDATE agents SET revoked_at = now() WHERE id = $1::uuid`, f.agent); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := f.svc.Decide(ctx, f.tenant, h.CallID, true, approvals.Decider{ID: "u1"}, "")
		done <- err
	}()
	// Wait (up to 3 s) for the decision to queue behind the revoke's row lock.
	for i := 0; i < 60; i++ {
		var waiting int
		_ = f.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting)
		if waiting > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := revoke.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, approvals.ErrUnavailable) {
		t.Fatalf("approve after revoke: %v", err)
	}
	if n := f.runs.Load(); n != 0 {
		t.Fatalf("revoked agent's call ran %d times", n)
	}
}

// AP-1 residual: a revoke (or grant delete) that commits after the approval
// and before the call runs stops it. The seam runs in exactly that gap.
func TestRevokeAfterApprovalStopsTheRun(t *testing.T) {
	cases := []struct {
		name, stmt, reason string
		inFlight           bool
	}{
		{"agent revoked", `UPDATE agents SET revoked_at = now() WHERE id = $1::uuid`, "agent revoked before execution", false},
		{"grant deleted", `DELETE FROM grants WHERE agent_id = $1::uuid`, "grant removed before execution", false},
		// Still uncommitted when the check runs: the check waits for it.
		{"revoke in flight", `UPDATE agents SET revoked_at = now() WHERE id = $1::uuid`, "agent revoked before execution", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			ctx := context.Background()
			h := f.hold(t)
			f.svc.SetBeforeExecute(func() {
				if !tc.inFlight {
					if _, err := f.pool.Exec(ctx, tc.stmt, f.agent); err != nil {
						t.Error(err)
					}
					return
				}
				tx, err := f.pool.Begin(ctx)
				if err != nil {
					t.Error(err)
					return
				}
				if _, err := tx.Exec(ctx, tc.stmt, f.agent); err != nil {
					t.Error(err)
				}
				go func() {
					// Commit once the execution check is queued behind the row lock.
					for i := 0; i < 60; i++ {
						var waiting int
						_ = f.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
							WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting)
						if waiting > 0 {
							break
						}
						time.Sleep(50 * time.Millisecond)
					}
					if err := tx.Commit(ctx); err != nil {
						t.Error(err)
					}
				}()
			})
			c, err := f.svc.Decide(ctx, f.tenant, h.CallID, true, approvals.Decider{ID: "u1"}, "")
			if err != nil {
				t.Fatal(err)
			}
			if n := f.runs.Load(); n != 0 {
				t.Fatalf("the tool ran %d times after the revoke", n)
			}
			if c.Status != approvals.StatusApproved || c.ExecutedAt == nil || c.Error == nil || *c.Error != "REVOKED" || c.Result != nil {
				t.Fatalf("call after revoke: %s executed=%v error=%v result=%s", c.Status, c.ExecutedAt, c.Error, c.Result)
			}
			events, _, err := audit.New(f.pool).List(ctx, f.tenant, audit.Filter{CallID: h.CallID})
			if err != nil || len(events) != 2 {
				t.Fatalf("audit rows for the call: %d %v", len(events), err)
			}
			exec, decided := events[0], events[1]
			if decided.Decision != "APPROVED" || exec.Decision != "DENIED" || exec.Stage != "execute" ||
				exec.Reason == nil || !strings.HasPrefix(*exec.Reason, tc.reason) || exec.Error == nil || *exec.Error != "REVOKED" {
				t.Fatalf("audit: %s/%s %v %v, then %s", exec.Decision, exec.Stage, exec.Reason, exec.Error, decided.Decision)
			}
			out, err := f.svc.StatusTool()(tools.WithCaller(ctx, f.agent), retrieval.Scope{Tenant: f.tenant},
				json.RawMessage(`{"call_id":"`+h.CallID+`"}`))
			if err != nil {
				t.Fatal(err)
			}
			v := out.(approvals.StatusView)
			if !v.Executed || v.Error == nil || *v.Error != "REVOKED" || v.ErrorDetail == nil ||
				!strings.Contains(*v.ErrorDetail, "did not run") || v.Result != nil {
				t.Fatalf("get_call_status: %+v", v)
			}
			// Settled once: nothing can run it later.
			if _, err := f.svc.Decide(ctx, f.tenant, h.CallID, true, approvals.Decider{ID: "u2"}, ""); !errors.Is(err, approvals.ErrDecided) {
				t.Fatalf("second approve: %v", err)
			}
		})
	}
}

// AP-4: ids that aren't uuids are "not found", never a database error.
func TestNonUUIDIDsAreNotFound(t *testing.T) {
	f := setup(t)
	ctx := tools.WithCaller(context.Background(), "not-a-uuid")
	_, err := f.svc.StatusTool()(ctx, retrieval.Scope{Tenant: f.tenant},
		json.RawMessage(`{"call_id":"00000000-0000-0000-0000-000000000000"}`))
	if !errors.Is(err, tools.ErrNotFound) {
		t.Fatalf("status with a non-uuid caller: %v", err)
	}
	if err := f.svc.LinkAudit(context.Background(), f.tenant, "x", 1); !errors.Is(err, approvals.ErrNotFound) {
		t.Fatalf("link non-uuid: %v", err)
	}
	for _, flt := range []audit.Filter{{AgentID: "x"}, {CallID: "'; --"}} {
		events, _, err := audit.New(f.pool).List(context.Background(), f.tenant, flt)
		if err != nil || len(events) != 0 {
			t.Fatalf("audit filter %+v: %d rows, %v", flt, len(events), err)
		}
	}
}
