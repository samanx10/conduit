package approvals_test

// Terminal states (Phase 8, W3): the expirer, the sweeper, withdraw_call,
// re-requests, idempotency keys, decider names and the status machine's
// trigger. Against real Postgres; skipped without DATABASE_URL.

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/audit"
	"github.com/samanx10/conduit/gateway/internal/pipeline"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

func (f fixture) holdArgs(t *testing.T, args string, ttl time.Duration, key string) pipeline.Hold {
	t.Helper()
	h, err := f.svc.Hold(context.Background(), pipeline.HoldRequest{Tenant: f.tenant, AgentID: f.agent,
		Tool: "reset_password", Args: json.RawMessage(args), TTL: ttl, IdempotencyKey: key})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (f fixture) rawStatus(t *testing.T, id string) string {
	t.Helper()
	var s string
	if err := f.pool.QueryRow(context.Background(), `SELECT status FROM tool_calls WHERE id = $1::uuid`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func (f fixture) events(t *testing.T, callID string) []audit.Event {
	t.Helper()
	ev, _, err := audit.New(f.pool).List(context.Background(), f.tenant, audit.Filter{CallID: callID, Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func (f fixture) status(t *testing.T, agent, id string) approvals.StatusView {
	t.Helper()
	out, err := f.svc.StatusTool()(tools.WithCaller(context.Background(), agent), retrieval.Scope{Tenant: f.tenant},
		json.RawMessage(`{"call_id":"`+id+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	return out.(approvals.StatusView)
}

func count(events []audit.Event, decision string) int {
	n := 0
	for _, e := range events {
		if e.Decision == decision {
			n++
		}
	}
	return n
}

// Reads compute "effectively expired" and never write; the expirer writes
// the state and one EXPIRED audit row per call, even with two gateways
// expiring at the same moment.
func TestExpirerIsIdempotentAcrossGateways(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	var ids []string
	for i := range 6 {
		h := f.holdArgs(t, `{"email":"e`+string(rune('a'+i))+`@acme.example","reason":"t"}`, 50*time.Millisecond, "")
		ids = append(ids, h.CallID)
	}
	time.Sleep(120 * time.Millisecond)

	c, err := f.svc.Get(ctx, f.tenant, ids[0])
	if err != nil || c.Status != approvals.StatusExpired || c.DecidedAt == nil {
		t.Fatalf("read of an overdue call: %v %v", c.Status, err)
	}
	if raw := f.rawStatus(t, ids[0]); raw != "pending" {
		t.Fatalf("a read wrote the expiry: %s", raw)
	}
	if _, err := f.svc.Decide(ctx, f.tenant, ids[0], true, approvals.Decider{ID: "u1"}, ""); !errors.Is(err, approvals.ErrDecided) {
		t.Fatalf("approve an overdue call: %v", err)
	}

	// A second gateway: its own service on the same database.
	other := approvals.New(f.pool, nil, nil, time.Hour, quiet)
	var wg sync.WaitGroup
	totals := make([]int, 2)
	for i, svc := range []*approvals.Service{f.svc, other} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := svc.ExpireDue(ctx)
			if err != nil {
				t.Error(err)
			}
			totals[i] = n
		}()
	}
	wg.Wait()
	if got := totals[0] + totals[1]; got < len(ids) {
		t.Fatalf("expired %d of %d", got, len(ids))
	}
	for _, id := range ids {
		if raw := f.rawStatus(t, id); raw != "expired" {
			t.Fatalf("%s: %s", id, raw)
		}
		ev := f.events(t, id)
		if count(ev, "EXPIRED") != 1 {
			t.Fatalf("%s: %d EXPIRED rows", id, count(ev, "EXPIRED"))
		}
	}
	// Running again changes nothing.
	if n, err := f.svc.ExpireDue(ctx); err != nil || n != 0 {
		t.Fatalf("second run: %d %v", n, err)
	}
	if count(f.events(t, ids[0]), "EXPIRED") != 1 {
		t.Fatal("second run wrote another row")
	}
}

// A run the gateway never finished (killed after it was marked executing,
// or before it started) is settled as execution_unknown by the sweeper,
// with an audit row, and get_call_status reports it as final.
func TestSweeperSettlesUnfinishedRuns(t *testing.T) {
	for _, tc := range []struct {
		name    string
		started bool
	}{{"killed mid-run", true}, {"killed before the run", false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			ctx := context.Background()
			h := f.hold(t)
			kill := func() { runtime.Goexit() }
			if tc.started {
				f.svc.SetDuringExecute(kill)
			} else {
				f.svc.SetBeforeExecute(kill)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = f.svc.Decide(ctx, f.tenant, h.CallID, true, approvals.Decider{ID: "u1", Name: "Priya"}, "")
			}()
			<-done
			want := "approved"
			if tc.started {
				want = "executing"
			}
			if raw := f.rawStatus(t, h.CallID); raw != want {
				t.Fatalf("after the kill: %s, want %s", raw, want)
			}
			if v := f.status(t, f.agent, h.CallID); v.Final || v.Status != want {
				t.Fatalf("status before the sweep: %+v", v)
			}
			// Not yet quiet for long enough: nothing happens.
			if n, err := f.svc.SweepUnknown(ctx, time.Hour); err != nil || n != 0 {
				t.Fatalf("early sweep: %d %v", n, err)
			}
			if n, err := f.svc.SweepUnknown(ctx, 0); err != nil || n != 1 {
				t.Fatalf("sweep: %d %v", n, err)
			}
			v := f.status(t, f.agent, h.CallID)
			if v.Status != approvals.StatusExecutionUnknown || !v.Final || v.Executed || v.StatusDetail == nil ||
				!strings.Contains(*v.StatusDetail, "unknown") {
				t.Fatalf("status after the sweep: %+v", v)
			}
			ev := f.events(t, h.CallID)
			var unknown *audit.Event
			for i := range ev {
				if ev[i].Error != nil && *ev[i].Error == approvals.CodeExecutionUnknown {
					unknown = &ev[i]
				}
			}
			if unknown == nil || unknown.Decision != "ERROR" || unknown.Stage != "execute" {
				t.Fatalf("audit rows: %+v", ev)
			}
			if f.runs.Load() != 0 {
				t.Fatalf("the tool ran %d times", f.runs.Load())
			}
			if n, _ := f.svc.SweepUnknown(ctx, 0); n != 0 {
				t.Fatal("swept twice")
			}
			if _, err := f.svc.Decide(ctx, f.tenant, h.CallID, true, approvals.Decider{ID: "u2"}, ""); !errors.Is(err, approvals.ErrDecided) {
				t.Fatalf("approve again: %v", err)
			}
		})
	}
}

// A tool that panics may have acted: the call ends execution_unknown at
// once, not "failed".
func TestToolPanicIsAnUnknownOutcome(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	var rows []store.Tool
	all, _ := store.New(ctx, f.pool.Config().ConnString())
	toolsRows, err := all.Tools(ctx, "")
	all.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range toolsRows {
		if r.Name == "reset_password" {
			rows = append(rows, r)
		}
	}
	reg, err := tools.NewRegistry(rows, map[string]tools.Func{"reset_password": func(context.Context, retrieval.Scope, json.RawMessage) (any, error) {
		panic("boom")
	}}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	grants, _ := store.New(ctx, f.pool.Config().ConnString())
	defer grants.Close()
	svc := approvals.New(f.pool, reg, grants, time.Hour, quiet)
	h := f.hold(t)
	c, err := svc.Decide(ctx, f.tenant, h.CallID, true, approvals.Decider{ID: "u1"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != approvals.StatusExecutionUnknown || c.ExecutedAt != nil {
		t.Fatalf("after a panic: %s executed=%v", c.Status, c.ExecutedAt)
	}
}

// The trigger refuses every step outside the machine, whatever the code does.
func TestStatusMachineRefusesIllegalSteps(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) error {
		_, err := f.pool.Exec(ctx, sql, args...)
		return err
	}
	refused := func(t *testing.T, err error) {
		t.Helper()
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || (pg.Code != "23514" && pg.Code != "42501") {
			t.Fatalf("want a refusal, got %v", err)
		}
	}
	pending := f.hold(t)
	refused(t, exec(`UPDATE tool_calls SET status = 'executing', execution_started_at = now() WHERE id = $1::uuid`, pending.CallID))
	refused(t, exec(`UPDATE tool_calls SET status = 'execution_unknown', decided_by = 'x', decided_at = now() WHERE id = $1::uuid`, pending.CallID))

	// Run one call to the end, then try to start it again.
	if _, err := f.svc.Decide(ctx, f.tenant, pending.CallID, true, approvals.Decider{ID: "u1"}, ""); err != nil {
		t.Fatal(err)
	}
	refused(t, exec(`UPDATE tool_calls SET status = 'executing', execution_started_at = now() WHERE id = $1::uuid`, pending.CallID))
	refused(t, exec(`UPDATE tool_calls SET status = 'execution_unknown' WHERE id = $1::uuid`, pending.CallID))
	refused(t, exec(`UPDATE tool_calls SET decided_by_name = 'someone else' WHERE id = $1::uuid`, pending.CallID))

	// executing > approved needs the result's time.
	h2 := f.holdArgs(t, `{"email":"b@acme.example","reason":"t"}`, 0, "")
	if err := exec(`UPDATE tool_calls SET status = 'approved', decided_by = 'u', decided_at = now() WHERE id = $1::uuid`, h2.CallID); err != nil {
		t.Fatal(err)
	}
	if err := exec(`UPDATE tool_calls SET status = 'executing', execution_started_at = now() WHERE id = $1::uuid`, h2.CallID); err != nil {
		t.Fatal(err)
	}
	refused(t, exec(`UPDATE tool_calls SET status = 'approved' WHERE id = $1::uuid`, h2.CallID))
	refused(t, exec(`UPDATE tool_calls SET execution_started_at = now() + interval '1 s' WHERE id = $1::uuid`, h2.CallID))

	// A withdrawn call can't be approved.
	h3 := f.holdArgs(t, `{"email":"c@acme.example","reason":"t"}`, 0, "")
	if err := exec(`UPDATE tool_calls SET status = 'withdrawn', decided_at = now() WHERE id = $1::uuid`, h3.CallID); err != nil {
		t.Fatal(err)
	}
	refused(t, exec(`UPDATE tool_calls SET status = 'approved', decided_by = 'u' WHERE id = $1::uuid`, h3.CallID))
}

// withdraw_call: only the calling agent's own pending call; idempotent; an
// audit row with the agent as the actor.
func TestWithdrawIsScopedAndIdempotent(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	h := f.hold(t)
	var otherAgent string
	if err := f.pool.QueryRow(ctx, `INSERT INTO agents (tenant_id, name, client_id, secret_hash, created_by)
		VALUES ($1, 'other', $1 || '_other', 'x', 'test') RETURNING id`, f.tenant).Scan(&otherAgent); err != nil {
		t.Fatal(err)
	}
	withdraw := f.svc.WithdrawTool()
	args := json.RawMessage(`{"call_id":"` + h.CallID + `","reason":"run cancelled"}`)
	if _, err := withdraw(tools.WithCaller(ctx, otherAgent), retrieval.Scope{Tenant: f.tenant}, args); !errors.Is(err, tools.ErrNotFound) {
		t.Fatalf("another agent's withdraw: %v", err)
	}
	if _, err := withdraw(tools.WithCaller(ctx, f.agent), retrieval.Scope{Tenant: "elsewhere"}, args); !errors.Is(err, tools.ErrNotFound) {
		t.Fatalf("withdraw from another tenant: %v", err)
	}
	if raw := f.rawStatus(t, h.CallID); raw != "pending" {
		t.Fatalf("after refused withdraws: %s", raw)
	}
	out, err := withdraw(tools.WithCaller(ctx, f.agent), retrieval.Scope{Tenant: f.tenant}, args)
	if err != nil {
		t.Fatal(err)
	}
	v := out.(approvals.StatusView)
	if v.Status != approvals.StatusWithdrawn || !v.Final || v.Reason == nil || *v.Reason != "withdrawn by the agent: run cancelled" {
		t.Fatalf("withdraw: %+v", v)
	}
	again, err := withdraw(tools.WithCaller(ctx, f.agent), retrieval.Scope{Tenant: f.tenant}, args)
	if err != nil || again.(approvals.StatusView).Status != approvals.StatusWithdrawn {
		t.Fatalf("second withdraw: %v %v", again, err)
	}
	ev := f.events(t, h.CallID)
	if count(ev, "WITHDRAWN") != 1 {
		t.Fatalf("WITHDRAWN rows: %d", count(ev, "WITHDRAWN"))
	}
	for _, e := range ev {
		if e.Decision == "WITHDRAWN" && (e.Actor == nil || *e.Actor != "agent:"+f.agent || e.Stage != "approval") {
			t.Fatalf("withdraw row: %+v", e)
		}
	}
	if _, err := f.svc.Decide(ctx, f.tenant, h.CallID, true, approvals.Decider{ID: "u1"}, ""); !errors.Is(err, approvals.ErrDecided) {
		t.Fatalf("approve a withdrawn call: %v", err)
	}
	// A call that already ran keeps its outcome.
	ran := f.holdArgs(t, `{"email":"r@acme.example","reason":"t"}`, 0, "")
	if _, err := f.svc.Decide(ctx, f.tenant, ran.CallID, true, approvals.Decider{ID: "u1"}, ""); err != nil {
		t.Fatal(err)
	}
	out, err = withdraw(tools.WithCaller(ctx, f.agent), retrieval.Scope{Tenant: f.tenant},
		json.RawMessage(`{"call_id":"`+ran.CallID+`"}`))
	if err != nil || out.(approvals.StatusView).Status != approvals.StatusApproved || !out.(approvals.StatusView).Executed {
		t.Fatalf("withdraw an executed call: %+v %v", out, err)
	}
	if _, err := withdraw(tools.WithCaller(ctx, f.agent), retrieval.Scope{Tenant: f.tenant},
		json.RawMessage(`{"call_id":"00000000-0000-0000-0000-000000000000"}`)); !errors.Is(err, tools.ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
}

// Re-requesting an unknown outcome makes a fresh held call that needs a new
// approval, linked both ways.
func TestRerequestAfterUnknown(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	h := f.hold(t)
	if _, err := f.svc.Rerequest(ctx, f.tenant, h.CallID, approvals.Decider{ID: "u1"}); !errors.Is(err, approvals.ErrNotRetryable) {
		t.Fatalf("re-request a pending call: %v", err)
	}
	f.svc.SetDuringExecute(func() { runtime.Goexit() })
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = f.svc.Decide(ctx, f.tenant, h.CallID, true, approvals.Decider{ID: "u1"}, "")
	}()
	<-done
	f.svc.SetDuringExecute(nil)
	if _, err := f.svc.SweepUnknown(ctx, 0); err != nil {
		t.Fatal(err)
	}
	fresh, err := f.svc.Rerequest(ctx, f.tenant, h.CallID, approvals.Decider{ID: "u9", Name: "Sam"})
	if err != nil {
		t.Fatal(err)
	}
	if fresh.ID == h.CallID || fresh.Status != approvals.StatusPending || fresh.RetryOf == nil || *fresh.RetryOf != h.CallID ||
		string(fresh.Args) == "" || fresh.RequestedAuditID == nil {
		t.Fatalf("re-request: %+v", fresh)
	}
	if v := f.status(t, f.agent, h.CallID); v.RetriedAs == nil || *v.RetriedAs != fresh.ID {
		t.Fatalf("old call does not point at the new one: %+v", v)
	}
	ev := f.events(t, fresh.ID)
	if len(ev) != 1 || ev[0].Decision != "PENDING_APPROVAL" || ev[0].Actor == nil || *ev[0].Actor != "u9" ||
		ev[0].Reason == nil || !strings.Contains(*ev[0].Reason, "re-requested by Sam") {
		t.Fatalf("re-request audit: %+v", ev)
	}
	// Asking again while it is pending gives the same call.
	twin, err := f.svc.Rerequest(ctx, f.tenant, h.CallID, approvals.Decider{ID: "u9"})
	if err != nil || twin.ID != fresh.ID {
		t.Fatalf("second re-request: %v %v", twin.ID, err)
	}
	c, err := f.svc.Decide(ctx, f.tenant, fresh.ID, true, approvals.Decider{ID: "u1"}, "")
	if err != nil || c.ExecutedAt == nil || f.runs.Load() != 1 {
		t.Fatalf("approve the re-request: %v %v runs=%d", c.Status, err, f.runs.Load())
	}
}

// An idempotency key makes a resend the same call in any state; the same
// key with other arguments is refused.
func TestIdempotencyKeyReturnsTheSameCall(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	args := `{"email":"k@acme.example","reason":"t"}`
	first := f.holdArgs(t, args, 0, "run-1:step-3")
	if !first.Created {
		t.Fatal("first hold not created")
	}
	if _, err := f.svc.Decide(ctx, f.tenant, first.CallID, false, approvals.Decider{ID: "u1"}, "no"); err != nil {
		t.Fatal(err)
	}
	again := f.holdArgs(t, args, 0, "run-1:step-3")
	if again.Created || again.CallID != first.CallID || again.Status != approvals.StatusRejected {
		t.Fatalf("resend after reject: %+v", again)
	}
	_, err := f.svc.Hold(ctx, pipeline.HoldRequest{Tenant: f.tenant, AgentID: f.agent, Tool: "reset_password",
		Args: json.RawMessage(`{"email":"other@acme.example","reason":"t"}`), IdempotencyKey: "run-1:step-3"})
	if !errors.Is(err, pipeline.ErrIdempotencyConflict) {
		t.Fatalf("same key, other args: %v", err)
	}
	// Without the key, the same arguments are a new call (the old one is decided).
	fresh := f.holdArgs(t, args, 0, "")
	if !fresh.Created || fresh.CallID == first.CallID {
		t.Fatalf("no key: %+v", fresh)
	}
}

// The decider's name and email are stored once, at decide time.
func TestDecisionStoresWhoDecided(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	h := f.hold(t)
	c, err := f.svc.Decide(ctx, f.tenant, h.CallID, false, approvals.Decider{ID: "user_42", Name: "Priya Nair",
		Email: "priya@acme.example"}, "not the owner")
	if err != nil {
		t.Fatal(err)
	}
	if c.DecidedBy == nil || *c.DecidedBy != "user_42" || c.DecidedByName == nil || *c.DecidedByName != "Priya Nair" ||
		c.DecidedByEmail == nil || *c.DecidedByEmail != "priya@acme.example" {
		t.Fatalf("decider: %v %v %v", c.DecidedBy, c.DecidedByName, c.DecidedByEmail)
	}
	for _, e := range f.events(t, h.CallID) {
		if e.Decision == "REJECTED" && (e.ActorName == nil || *e.ActorName != "Priya Nair" ||
			!strings.HasPrefix(*e.Reason, "rejected by Priya Nair")) {
			t.Fatalf("audit row: %+v", e)
		}
	}
}

// Policies: one agent's row beats the every-agent row; a write drops the
// cache at once; another gateway's cache follows within its TTL; the
// creator can't approve when the rule needs a second person, unless the
// workspace allows self-approval.
func TestPoliciesAndSelfApproval(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, $1) ON CONFLICT DO NOTHING`, f.tenant); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = f.pool.Exec(context.Background(), `DELETE FROM tenants WHERE id = $1`, f.tenant) })
	by := adminlog.Actor{ID: "admin_1", Name: "Ada"}
	pols := approvals.NewPolicies(f.pool, time.Hour)
	remote := approvals.NewPolicies(f.pool, 50*time.Millisecond)
	if _, ok, err := pols.ForCall(ctx, f.tenant, "search_documents", f.agent); ok || err != nil {
		t.Fatalf("no policy yet: %v %v", ok, err)
	}
	_, _, _ = remote.ForCall(ctx, f.tenant, "search_documents", f.agent)
	if _, err := pols.Put(ctx, f.tenant, approvals.PolicyInput{Tool: "search_documents", Mode: "hold"}, by); err != nil {
		t.Fatal(err)
	}
	p, ok, err := pols.ForCall(ctx, f.tenant, "search_documents", f.agent)
	if err != nil || !ok || p.Mode != "hold" {
		t.Fatalf("after put (same gateway): %+v %v %v", p, ok, err)
	}
	if _, ok, _ := remote.ForCall(ctx, f.tenant, "search_documents", f.agent); ok {
		t.Fatal("the other gateway's cache was not stale: the test proves nothing")
	}
	time.Sleep(80 * time.Millisecond)
	if p, ok, _ := remote.ForCall(ctx, f.tenant, "search_documents", f.agent); !ok || p.Mode != "hold" {
		t.Fatalf("other gateway after its TTL: %+v %v", p, ok)
	}
	ttl := 900
	if _, err := pols.Put(ctx, f.tenant, approvals.PolicyInput{Tool: "search_documents", AgentID: f.agent, Mode: "deny"}, by); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := pols.ForCall(ctx, f.tenant, "search_documents", f.agent); p.Mode != "deny" {
		t.Fatalf("agent row should win: %+v", p)
	}
	if p, _, _ := pols.ForCall(ctx, f.tenant, "search_documents", "00000000-0000-0000-0000-000000000001"); p.Mode != "hold" {
		t.Fatalf("other agents keep the workspace row: %+v", p)
	}
	if _, err := pols.Put(ctx, f.tenant, approvals.PolicyInput{Tool: "reset_password", Mode: "allow", TTLSeconds: &ttl}, by); !errors.Is(err, approvals.ErrBadPolicy) {
		t.Fatalf("ttl on allow: %v", err)
	}
	if _, err := pols.Put(ctx, f.tenant, approvals.PolicyInput{Tool: "reset_password", Mode: "hold", TTLSeconds: &ttl,
		RequireDistinct: true}, by); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := pols.ForCall(ctx, f.tenant, "reset_password", f.agent); p.TTL != 15*time.Minute {
		t.Fatalf("ttl: %+v", p)
	}
	list, err := pols.List(ctx, f.tenant)
	if err != nil || len(list) != 3 {
		t.Fatalf("list: %d %v", len(list), err)
	}
	logged, err := adminlog.Recent(ctx, f.pool, f.tenant, 10)
	if err != nil || len(logged) != 3 || logged[0].Action != adminlog.PolicySet {
		t.Fatalf("policy changes logged: %+v %v", logged, err)
	}

	f.svc.SetPolicies(pols)
	h := f.hold(t)
	// The fixture's agent was created by "test".
	if _, err := f.svc.Decide(ctx, f.tenant, h.CallID, true, approvals.Decider{ID: "test"}, ""); !errors.Is(err, approvals.ErrSelfApproval) {
		t.Fatalf("creator approving: %v", err)
	}
	if _, err := f.svc.Decide(ctx, f.tenant, h.CallID, false, approvals.Decider{ID: "test"}, ""); err != nil {
		t.Fatalf("creator rejecting is fine: %v", err)
	}
	h2 := f.holdArgs(t, `{"email":"s@acme.example","reason":"t"}`, 0, "")
	if _, err := f.pool.Exec(ctx, `INSERT INTO workspace_settings (tenant_id, allow_self_approval, updated_by)
		VALUES ($1, true, 'admin_1')`, f.tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Decide(ctx, f.tenant, h2.CallID, true, approvals.Decider{ID: "test"}, ""); err != nil {
		t.Fatalf("self-approval allowed by the workspace: %v", err)
	}
	// Removing a policy logs it and the tool's risk decides again.
	for _, pol := range list {
		if err := pols.Delete(ctx, f.tenant, pol.ID, by); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok, _ := pols.ForCall(ctx, f.tenant, "reset_password", f.agent); ok {
		t.Fatal("deleted policy still applies")
	}
}
