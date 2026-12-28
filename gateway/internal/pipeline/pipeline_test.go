package pipeline_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samanx10/conduit/gateway/internal/audit"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/obs"
	"github.com/samanx10/conduit/gateway/internal/pipeline"
	"github.com/samanx10/conduit/gateway/internal/ratelimit"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/testdb"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

const echoSchema = `{"type":"object","properties":{"q":{"type":"string","minLength":1},"n":{"type":"integer","maximum":20},"p":{"type":"string","pattern":"^[a-z]+$"}},"required":["q"],"additionalProperties":false}`

func registry(t *testing.T, run tools.Func) *tools.Registry {
	t.Helper()
	rows := []store.Tool{
		{Name: "echo", Description: "echo", InputSchema: json.RawMessage(echoSchema), Risk: "low", Enabled: true},
		{Name: "off", Description: "disabled", InputSchema: json.RawMessage(`{"type":"object"}`), Risk: "low", Enabled: false},
		{Name: "unimplemented", Description: "no code", InputSchema: json.RawMessage(`{"type":"object"}`), Risk: "high", Enabled: true},
	}
	if run == nil {
		run = func(_ context.Context, s retrieval.Scope, args json.RawMessage) (any, error) {
			return map[string]any{"tenant": s.Tenant}, nil
		}
	}
	funcs := map[string]tools.Func{"echo": run, "off": run}
	reg, err := tools.NewRegistry(rows, funcs, quiet)
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

type fakeGrants map[string]bool

func (f fakeGrants) HasGrant(_ context.Context, tenant, agent, tool string) (bool, error) {
	if v, ok := f["err"]; ok && v {
		return false, errors.New("db down")
	}
	return f[tenant+"/"+agent+"/"+tool], nil
}

func call(tool, args string) *pipeline.Call {
	return &pipeline.Call{Agent: &pipeline.Agent{ID: "a1", Tenant: "acme"}, Tool: tool, Args: json.RawMessage(args)}
}

func TestTenantScopeStage(t *testing.T) {
	cases := []struct {
		name  string
		agent *pipeline.Agent
		want  pipeline.Code
	}{
		{"agent with tenant", &pipeline.Agent{ID: "a", Tenant: "acme"}, ""},
		{"agent without tenant", &pipeline.Agent{ID: "a"}, pipeline.Denied},
		{"no agent", nil, pipeline.Denied},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &pipeline.Call{Agent: tc.agent}
			if got := (pipeline.TenantScope{}).Run(context.Background(), c).Code; got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
			if tc.want == "" && c.Scope.Tenant != tc.agent.Tenant {
				t.Fatalf("scope tenant %q", c.Scope.Tenant)
			}
		})
	}
}

func TestGrantStage(t *testing.T) {
	reg := registry(t, nil)
	cases := []struct {
		name   string
		tool   string
		grants fakeGrants
		want   pipeline.Code
	}{
		{"granted", "echo", fakeGrants{"acme/a1/echo": true}, ""},
		{"not granted", "echo", fakeGrants{}, pipeline.Denied},
		{"granted in another tenant only", "echo", fakeGrants{"globex/a1/echo": true}, pipeline.Denied},
		{"unknown tool", "nope", fakeGrants{"acme/a1/nope": true}, pipeline.Denied},
		{"disabled tool", "off", fakeGrants{"acme/a1/off": true}, pipeline.Denied},
		{"registry row without code", "unimplemented", fakeGrants{"acme/a1/unimplemented": true}, pipeline.Denied},
		{"grant store down fails closed", "echo", fakeGrants{"err": true}, pipeline.Error},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := call(tc.tool, `{}`)
			(pipeline.TenantScope{}).Run(context.Background(), c)
			got := pipeline.Grant{Tools: reg, Grants: tc.grants}.Run(context.Background(), c)
			if got.Code != tc.want {
				t.Fatalf("got %q want %q", got.Code, tc.want)
			}
		})
	}
}

func TestValidateStage(t *testing.T) {
	entry, _, _ := registry(t, nil).Lookup(context.Background(), "acme", "echo")
	cases := []struct {
		name, args string
		want       pipeline.Code
	}{
		{"valid", `{"q":"hello","n":3}`, ""},
		{"missing required", `{}`, pipeline.InvalidArgs},
		{"empty body means {}", ``, pipeline.InvalidArgs},
		{"wrong type", `{"q":5}`, pipeline.InvalidArgs},
		{"over maximum", `{"q":"x","n":21}`, pipeline.InvalidArgs},
		{"unknown property", `{"q":"x","tenant":"globex"}`, pipeline.InvalidArgs},
		{"not an object", `["q"]`, pipeline.InvalidArgs},
		{"not JSON", `{"q":`, pipeline.InvalidArgs},
		{"pattern failure does not echo the value", `{"q":"x","p":"SECRETVALUE"}`, pipeline.InvalidArgs},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := call("echo", tc.args)
			c.Entry = entry
			got := (pipeline.Validate{}).Run(context.Background(), c)
			if got.Code != tc.want {
				t.Fatalf("got %q (%s) want %q", got.Code, got.Reason, tc.want)
			}
			if got.Code == pipeline.InvalidArgs && got.Reason == "" {
				t.Fatal("INVALID_ARGS without a reason")
			}
			if got.Code == pipeline.InvalidArgs && strings.Contains(got.Reason, "SECRETVALUE") {
				t.Fatalf("the reason echoes the caller's value: %s", got.Reason)
			}
		})
	}
}

type brokenLimiter struct{}

func (brokenLimiter) Allow(context.Context, string, ratelimit.Limit) (ratelimit.Result, error) {
	return ratelimit.Result{}, errors.New("redis down")
}

func TestRateLimitStage(t *testing.T) {
	limit := ratelimit.Limit{PerMinute: 60, Burst: 3}
	t.Run("burst then refused, per agent and tool", func(t *testing.T) {
		stage := pipeline.Limiter{Store: ratelimit.NewMemory(), Limit: limit}
		var codes []pipeline.Code
		for range 5 {
			c := call("echo", `{}`)
			(pipeline.TenantScope{}).Run(context.Background(), c)
			codes = append(codes, stage.Run(context.Background(), c).Code)
		}
		want := []pipeline.Code{"", "", "", pipeline.RateLimited, pipeline.RateLimited}
		for i := range want {
			if codes[i] != want[i] {
				t.Fatalf("call %d: got %q want %q (all %v)", i, codes[i], want[i], codes)
			}
		}
		other := call("other_tool", `{}`)
		(pipeline.TenantScope{}).Run(context.Background(), other)
		if got := stage.Run(context.Background(), other).Code; got != "" {
			t.Fatalf("another tool shares the bucket: %q", got)
		}
	})
	t.Run("store down fails closed", func(t *testing.T) {
		c := call("echo", `{}`)
		(pipeline.TenantScope{}).Run(context.Background(), c)
		if got := (pipeline.Limiter{Store: brokenLimiter{}, Limit: limit}).Run(context.Background(), c).Code; got != pipeline.Error {
			t.Fatalf("got %q", got)
		}
	})
}

type fakeHolds struct {
	err    error
	reqs   []pipeline.HoldRequest
	linked map[string]int64
	// twin: every hold finds an identical call already pending.
	twin     bool
	canceled []string
}

func (f *fakeHolds) Hold(_ context.Context, r pipeline.HoldRequest) (pipeline.Hold, error) {
	if f.err != nil {
		return pipeline.Hold{}, f.err
	}
	f.reqs = append(f.reqs, r)
	return pipeline.Hold{CallID: "call-1", Created: !f.twin && len(f.reqs) == 1, ExpiresAt: time.Now().Add(time.Hour)}, nil
}

// LinkAudit sets the link once, like the real one (requested_audit_id IS NULL).
func (f *fakeHolds) LinkAudit(_ context.Context, _, callID string, auditID int64) error {
	if f.linked == nil {
		f.linked = map[string]int64{}
	}
	if _, ok := f.linked[callID]; !ok {
		f.linked[callID] = auditID
	}
	return nil
}

func (f *fakeHolds) CancelHold(_ context.Context, _, callID, reason string) error {
	if reason != "audit unavailable" {
		return errors.New("unexpected reason " + reason)
	}
	f.canceled = append(f.canceled, callID)
	return nil
}

func holdPipeline(t *testing.T, holds *fakeHolds, sink *memAudit) *pipeline.Pipeline {
	t.Helper()
	rows := []store.Tool{{Name: "reset", Description: "r", Risk: "high", Enabled: true,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"email":{"type":"string"}},"additionalProperties":false}`)}}
	reg, err := tools.NewRegistry(rows, map[string]tools.Func{"reset": func(context.Context, retrieval.Scope, json.RawMessage) (any, error) {
		t.Fatal("a held call executed")
		return nil, nil
	}}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	return pipeline.New(reg, fakeGrants{"acme/a1/reset": true}, pipeline.Limiter{Store: ratelimit.NewMemory(), Limit: ratelimit.Limit{PerMinute: 600, Burst: 10}}, holds, sink, quiet)
}

// GW-4: a hold the risk gate created is withdrawn when its request's audit
// row can't be written, so nothing approvable is left without a trace.
func TestHoldWithdrawnWhenAuditFails(t *testing.T) {
	holds, sink := &fakeHolds{}, &memAudit{fail: true}
	out := holdPipeline(t, holds, sink).Run(context.Background(), call("reset", `{"email":"x@y.z"}`))
	if out.Code != pipeline.Error || out.Hold != nil {
		t.Fatalf("got %s hold=%v", out.Code, out.Hold)
	}
	if len(holds.canceled) != 1 || holds.canceled[0] != "call-1" {
		t.Fatalf("canceled %v", holds.canceled)
	}
	if len(holds.linked) != 0 {
		t.Fatalf("linked %v", holds.linked)
	}
}

// A re-send that finds a pending twin is not the twin's creator: a failed
// audit write must not withdraw it.
func TestTwinNotWithdrawnWhenAuditFails(t *testing.T) {
	holds, sink := &fakeHolds{twin: true}, &memAudit{fail: true}
	holdPipeline(t, holds, sink).Run(context.Background(), call("reset", `{"email":"x@y.z"}`))
	if len(holds.canceled) != 0 {
		t.Fatalf("canceled %v", holds.canceled)
	}
}

// GW-4: a hold left unlinked (its creator's link failed) is linked by the
// first audited re-send, and only once.
func TestTwinLinksUnlinkedHold(t *testing.T) {
	holds, sink := &fakeHolds{twin: true}, &memAudit{}
	p := holdPipeline(t, holds, sink)
	for range 2 {
		if out := p.Run(context.Background(), call("reset", `{"email":"x@y.z"}`)); out.Code != pipeline.PendingApproval {
			t.Fatalf("got %s", out.Code)
		}
	}
	if holds.linked["call-1"] != 1 {
		t.Fatalf("linked %v", holds.linked)
	}
}

func TestRiskGate(t *testing.T) {
	ctx := context.Background()
	high := func() *pipeline.Call {
		c := call("reset", `{"email":"a@b.c"}`)
		c.TraceID = "tr"
		(pipeline.TenantScope{}).Run(ctx, c)
		c.Entry = &tools.Entry{Tool: store.Tool{Name: "reset", Risk: "high"}}
		return c
	}
	t.Run("low risk carries on and holds nothing", func(t *testing.T) {
		holds := &fakeHolds{}
		c := call("echo", `{}`)
		c.Entry = &tools.Entry{Tool: store.Tool{Name: "echo", Risk: "low"}}
		if got := (pipeline.RiskGate{Holds: holds}).Run(ctx, c); got.Decided() || len(holds.reqs) != 0 {
			t.Fatalf("low risk decided %q, %d holds", got.Code, len(holds.reqs))
		}
	})
	t.Run("high risk is held with its exact args", func(t *testing.T) {
		holds := &fakeHolds{}
		c := high()
		got := (pipeline.RiskGate{Holds: holds}).Run(ctx, c)
		if got.Code != pipeline.PendingApproval || c.Hold == nil || c.Hold.CallID != "call-1" {
			t.Fatalf("got %+v hold %+v", got, c.Hold)
		}
		r := holds.reqs[0]
		if r.Tenant != "acme" || r.AgentID != "a1" || r.Tool != "reset" || string(r.Args) != `{"email":"a@b.c"}` || r.TraceID != "tr" {
			t.Fatalf("hold request %+v", r)
		}
	})
	t.Run("no approval store fails closed", func(t *testing.T) {
		if got := (pipeline.RiskGate{}).Run(ctx, high()); got.Code != pipeline.Error {
			t.Fatalf("got %q", got.Code)
		}
	})
	t.Run("store error fails closed", func(t *testing.T) {
		if got := (pipeline.RiskGate{Holds: &fakeHolds{err: errors.New("db")}}).Run(ctx, high()); got.Code != pipeline.Error {
			t.Fatalf("got %q", got.Code)
		}
	})
}

// A high-risk tool never runs from the pipeline, even with the risk gate left out.
func TestExecuteRefusesHighRisk(t *testing.T) {
	ran := false
	c := call("reset", `{}`)
	c.Entry = &tools.Entry{Tool: store.Tool{Risk: "high"}, Run: func(context.Context, retrieval.Scope, json.RawMessage) (any, error) {
		ran = true
		return nil, nil
	}}
	if got := (pipeline.Execute{}).Run(context.Background(), c); got.Code != pipeline.Error || ran {
		t.Fatalf("got %q, ran=%v", got.Code, ran)
	}
}

func TestPipelineHoldsHighRisk(t *testing.T) {
	ran := false
	rows := []store.Tool{{Name: "reset", Description: "r", Risk: "high", Enabled: true,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"email":{"type":"string"}},"additionalProperties":false}`)}}
	reg, err := tools.NewRegistry(rows, map[string]tools.Func{"reset": func(context.Context, retrieval.Scope, json.RawMessage) (any, error) {
		ran = true
		return "done", nil
	}}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	holds, sink := &fakeHolds{}, &memAudit{}
	p := pipeline.New(reg, fakeGrants{"acme/a1/reset": true}, pipeline.Limiter{Store: ratelimit.NewMemory(), Limit: ratelimit.Limit{PerMinute: 600, Burst: 10}}, holds, sink, quiet)
	for i := range 2 {
		out := p.Run(context.Background(), call("reset", `{"email":"x@y.z"}`))
		if out.Code != pipeline.PendingApproval || out.Stage != "risk" || out.Hold == nil || out.Result != nil {
			t.Fatalf("call %d: %s at %s hold=%v", i, out.Code, out.Stage, out.Hold)
		}
		e := sink.events[i]
		if e.Decision != "PENDING_APPROVAL" || e.CallID == nil || *e.CallID != "call-1" {
			t.Fatalf("audit row %+v", e)
		}
	}
	if ran {
		t.Fatal("a held call executed")
	}
	// Only the request that created the hold is linked to it.
	if holds.linked["call-1"] != 1 {
		t.Fatalf("linked %v", holds.linked)
	}
}

func TestExecuteStage(t *testing.T) {
	cases := []struct {
		name    string
		run     tools.Func
		want    pipeline.Code
		wantErr bool
	}{
		{"ok", func(context.Context, retrieval.Scope, json.RawMessage) (any, error) { return 1, nil }, "", false},
		{"not found is an allowed call", func(context.Context, retrieval.Scope, json.RawMessage) (any, error) { return nil, tools.ErrNotFound }, pipeline.Allowed, true},
		{"tool failure", func(context.Context, retrieval.Scope, json.RawMessage) (any, error) { return nil, errors.New("boom") }, pipeline.Error, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := call("echo", `{"q":"x"}`)
			c.Entry = &tools.Entry{Run: tc.run}
			got := (pipeline.Execute{}).Run(context.Background(), c)
			if got.Code != tc.want || (got.Err != nil) != tc.wantErr {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

type fakeVerifier struct{ claims auth.AgentClaims }

func (f fakeVerifier) Verify(token string) (auth.AgentClaims, error) {
	if token != "good" {
		return auth.AgentClaims{}, auth.ErrInvalidToken
	}
	return f.claims, nil
}

type fakeAgents struct {
	active bool
	err    error
}

func (f fakeAgents) AgentState(context.Context, string, string) (store.AgentAuth, error) {
	return store.AgentAuth{Active: f.active, Groups: []string{"hr"}}, f.err
}

type fakeKeys map[string]store.MCPKeyAuth

func (f fakeKeys) MCPKeyAuth(_ context.Context, id string) (store.MCPKeyAuth, error) {
	if rec, ok := f[id]; ok {
		return rec, nil
	}
	return store.MCPKeyAuth{}, store.ErrNotFound
}

type seen struct{ agents, keys []string }

func (s *seen) AgentSeen(agentID, keyID string) {
	s.agents = append(s.agents, agentID)
	s.keys = append(s.keys, keyID)
}

func TestAuthenticatorMCPKeys(t *testing.T) {
	now := time.Now()
	mint := func() auth.MCPKey {
		k, err := auth.NewMCPKey()
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	good, expired, revoked, agentGone := mint(), mint(), mint(), mint()
	rec := func(k auth.MCPKey) store.MCPKeyAuth {
		return store.MCPKeyAuth{KeyID: k.ID, AgentID: "a1", Tenant: "acme", SecretHash: k.Hash,
			ExpiresAt: now.Add(time.Hour), Groups: []string{"finance"}}
	}
	keys := fakeKeys{good.ID: rec(good), expired.ID: rec(expired), revoked.ID: rec(revoked), agentGone.ID: rec(agentGone)}
	r := keys[expired.ID]
	r.ExpiresAt = now.Add(-time.Second)
	keys[expired.ID] = r
	r = keys[revoked.ID]
	r.KeyRevoked = true
	keys[revoked.ID] = r
	r = keys[agentGone.ID]
	r.AgentRevoked = true
	keys[agentGone.ID] = r

	s := &seen{}
	a := pipeline.Authenticator{Tokens: fakeVerifier{}, Agents: fakeAgents{active: true}, Keys: keys, Seen: s,
		Now: func() time.Time { return now }}
	agent, err := a.Authenticate(context.Background(), good.Key)
	if err != nil || agent.ID != "a1" || agent.Tenant != "acme" || agent.KeyID != good.ID || agent.Groups[0] != "finance" {
		t.Fatalf("good key: %+v %v", agent, err)
	}
	if len(s.agents) != 1 || s.keys[0] != good.ID {
		t.Fatalf("activity not recorded: %+v", s)
	}
	wrongSecret := good.Key[:len(good.Key)-4] + "AAAA"
	unknown := mint()
	for name, tc := range map[string]struct {
		key  string
		want error
	}{
		"expired":       {expired.Key, pipeline.ErrUnauthenticated},
		"key revoked":   {revoked.Key, pipeline.ErrUnauthenticated},
		"agent revoked": {agentGone.Key, pipeline.ErrRevoked},
		"wrong secret":  {wrongSecret, pipeline.ErrUnauthenticated},
		"unknown id":    {unknown.Key, pipeline.ErrUnauthenticated},
		"malformed":     {"cak_nope", pipeline.ErrUnauthenticated},
	} {
		if _, err := a.Authenticate(context.Background(), tc.key); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v want %v", name, err, tc.want)
		}
	}
	if len(s.agents) != 1 {
		t.Fatalf("refused requests were recorded as activity: %+v", s)
	}
	// Without a key store, keys are refused outright.
	if _, err := (pipeline.Authenticator{Tokens: fakeVerifier{}, Agents: fakeAgents{active: true}}).
		Authenticate(context.Background(), good.Key); !errors.Is(err, pipeline.ErrUnauthenticated) {
		t.Fatalf("key accepted with no key store: %v", err)
	}
}

func TestTenantScopeCarriesAgentGroups(t *testing.T) {
	call := &pipeline.Call{Agent: &pipeline.Agent{ID: "a1", Tenant: "acme", Groups: []string{"hr"}}}
	if d := (pipeline.TenantScope{}).Run(context.Background(), call); d.Decided() {
		t.Fatal(d)
	}
	if call.Scope.Tenant != "acme" || len(call.Scope.Groups) != 1 || call.Scope.Groups[0] != "hr" {
		t.Fatalf("scope = %+v", call.Scope)
	}
	call.Agent.Groups[0] = "changed"
	if call.Scope.Groups[0] != "hr" {
		t.Fatal("scope shares the agent's slice")
	}
}

func TestAuthenticator(t *testing.T) {
	claims := auth.AgentClaims{AgentID: "a1", Tenant: "acme"}
	cases := []struct {
		name   string
		token  string
		agents fakeAgents
		want   error
	}{
		{"valid and active", "good", fakeAgents{active: true}, nil},
		{"bad token", "bad", fakeAgents{active: true}, pipeline.ErrUnauthenticated},
		{"revoked", "good", fakeAgents{active: false}, pipeline.ErrRevoked},
		{"store down", "good", fakeAgents{err: errors.New("db")}, errors.New("db")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := pipeline.Authenticator{Tokens: fakeVerifier{claims}, Agents: tc.agents}
			agent, err := a.Authenticate(context.Background(), tc.token)
			switch {
			case tc.want == nil && (err != nil || agent.ID != "a1" || agent.Tenant != "acme"):
				t.Fatalf("got %+v %v", agent, err)
			case tc.want != nil && err == nil:
				t.Fatal("accepted")
			case tc.want != nil && (tc.want == pipeline.ErrUnauthenticated || tc.want == pipeline.ErrRevoked) && !errors.Is(err, tc.want):
				t.Fatalf("got %v want %v", err, tc.want)
			}
		})
	}
	if got := (pipeline.Authenticate{}).Run(context.Background(), &pipeline.Call{}).Code; got != pipeline.Denied {
		t.Fatalf("stage 1 let an unauthenticated call through: %q", got)
	}
}

type memAudit struct {
	events []audit.Event
	fail   bool
	// Refusal windows, like audit.Log.WriteRefusal: key -> the window's row.
	windows    map[string]int64
	suppressed map[int64]int
}

func (m *memAudit) WriteRefusal(ctx context.Context, e audit.Event, toolKey string, at time.Time) (int64, bool, error) {
	if m.fail {
		return 0, false, errors.New("audit down")
	}
	if m.windows == nil {
		m.windows, m.suppressed = map[string]int64{}, map[int64]int{}
	}
	k := strings.Join([]string{e.TenantID, e.AgentID, toolKey, e.Decision, at.UTC().Truncate(audit.RefusalWindow).String()}, "|")
	if id, ok := m.windows[k]; ok {
		m.suppressed[id]++
		return id, false, nil
	}
	id, err := m.Write(ctx, e)
	m.windows[k] = id
	return id, true, err
}

func (m *memAudit) Write(_ context.Context, e audit.Event) (int64, error) {
	if m.fail {
		return 0, errors.New("audit down")
	}
	m.events = append(m.events, e)
	return int64(len(m.events)), nil
}

// Every outcome writes exactly one audit row, with the deciding stage and a
// timing for every stage that ran.
func TestPipelineAlwaysAudits(t *testing.T) {
	reg := registry(t, nil)
	grants := fakeGrants{"acme/a1/echo": true}
	cases := []struct {
		name, tool, args string
		limit            ratelimit.Limit
		want             pipeline.Code
		stage            string
	}{
		{"allowed", "echo", `{"q":"hi"}`, ratelimit.Limit{PerMinute: 600, Burst: 10}, pipeline.Allowed, "execute"},
		{"denied", "nope", `{}`, ratelimit.Limit{PerMinute: 600, Burst: 10}, pipeline.Denied, "grant"},
		{"invalid", "echo", `{"q":""}`, ratelimit.Limit{PerMinute: 600, Burst: 10}, pipeline.InvalidArgs, "validate"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sink := &memAudit{}
			p := pipeline.New(reg, grants, pipeline.Limiter{Store: ratelimit.NewMemory(), Limit: tc.limit}, nil, sink, quiet)
			c := call(tc.tool, tc.args)
			c.TraceID = "trace-1"
			c.AuthUS = 250
			out := p.Run(context.Background(), c)
			if out.Code != tc.want || out.Stage != tc.stage {
				t.Fatalf("got %s at %s (%s)", out.Code, out.Stage, out.Reason)
			}
			if len(sink.events) != 1 {
				t.Fatalf("%d audit rows", len(sink.events))
			}
			e := sink.events[0]
			if e.Decision != string(tc.want) || e.TraceID == nil || *e.TraceID != "trace-1" || e.TenantID != "acme" || e.AgentID != "a1" {
				t.Fatalf("bad audit row %+v", e)
			}
			if e.StageUS["authenticate"] < 250 {
				t.Fatalf("edge auth time missing: %v", e.StageUS)
			}
			if out.Code == pipeline.Allowed && out.Result == nil {
				t.Fatal("allowed without a result")
			}
			if out.Code != pipeline.Allowed && out.Result != nil {
				t.Fatal("refused call returned a result")
			}
		})
	}

	t.Run("no audit, no result", func(t *testing.T) {
		p := pipeline.New(reg, grants, pipeline.Limiter{Store: ratelimit.NewMemory(), Limit: ratelimit.Limit{PerMinute: 60, Burst: 5}}, nil, &memAudit{fail: true}, quiet)
		out := p.Run(context.Background(), call("echo", `{"q":"x"}`))
		if out.Code != pipeline.Error || out.Result != nil {
			t.Fatalf("got %s with result %v", out.Code, out.Result)
		}
	})
}

func TestMemoryLimiterRefills(t *testing.T) {
	m := ratelimit.NewMemory()
	limit := ratelimit.Limit{PerMinute: 6000, Burst: 1} // one per 10ms
	ctx := context.Background()
	if r, _ := m.Allow(ctx, "k", limit); !r.Allowed {
		t.Fatal("first call refused")
	}
	if r, _ := m.Allow(ctx, "k", limit); r.Allowed || r.RetryAfter <= 0 {
		t.Fatalf("second call allowed: %+v", r)
	}
	time.Sleep(15 * time.Millisecond)
	if r, _ := m.Allow(ctx, "k", limit); !r.Allowed {
		t.Fatal("not refilled")
	}
}

// AP-5: secret-looking keys beyond the first list are masked; short words
// only as whole words, so a tool's own keys are kept.
func TestRedactMoreSecretKeys(t *testing.T) {
	in := `{"passwd":"s1","db_pwd":"s2","private_key":"s3","Cookie":"s4","session_id":"s5","otp":"s6",` +
		`"smsOTP":"s7","Bearer":"s8","footprint":"keep1","query":"keep2","chunk_id":"keep3","email":"keep4","reason":"keep5","call_id":"keep6"}`
	got := string(audit.Redact(json.RawMessage(in)))
	for i := 1; i <= 8; i++ {
		if strings.Contains(got, fmt.Sprintf(`"s%d"`, i)) {
			t.Fatalf("s%d stored: %s", i, got)
		}
	}
	for i := 1; i <= 6; i++ {
		if !strings.Contains(got, fmt.Sprintf(`"keep%d"`, i)) {
			t.Fatalf("keep%d masked: %s", i, got)
		}
	}
}

// AP-5: an INVALID_ARGS row stores only the keys the tool's schema has, and
// how many others were dropped.
func TestInvalidArgsStoreSchemaKeysOnly(t *testing.T) {
	sink := &memAudit{}
	p := pipeline.New(registry(t, nil), fakeGrants{"acme/a1/echo": true},
		pipeline.Limiter{Store: ratelimit.NewMemory(), Limit: ratelimit.Limit{PerMinute: 600, Burst: 10}}, nil, sink, quiet)
	out := p.Run(context.Background(), call("echo", `{"q":"x","tenant":"globex","hint":"HUNTER2"}`))
	if out.Code != pipeline.InvalidArgs || len(sink.events) != 1 {
		t.Fatalf("got %s, %d rows", out.Code, len(sink.events))
	}
	var args map[string]any
	if err := json.Unmarshal(sink.events[0].Args, &args); err != nil {
		t.Fatal(err)
	}
	if len(args) != 2 || args["q"] != "x" || args["_dropped_keys"] != float64(2) {
		t.Fatalf("stored %s", sink.events[0].Args)
	}
}

func TestRedactArgs(t *testing.T) {
	got := string(audit.Redact(json.RawMessage(`{"email":"a@b.c","password":"hunter2","nested":{"api_key":"k"}}`)))
	for _, leaked := range []string{"hunter2", `"k"`} {
		if strings.Contains(got, leaked) {
			t.Fatalf("secret stored: %s", got)
		}
	}
	big := `{"q":"` + strings.Repeat("x", 5000) + `"}`
	if len(audit.Redact(json.RawMessage(big))) > 2048 {
		t.Fatal("args not capped")
	}
}

// CD-014: the per-agent limit runs before the grant stage, over every tool,
// so refused calls are metered too.
func TestAgentLimitRunsBeforeGrant(t *testing.T) {
	reg := registry(t, nil)
	grants := fakeGrants{"acme/a1/echo": true}
	limiter := pipeline.Limiter{Store: ratelimit.NewMemory(), Limit: ratelimit.Limit{PerMinute: 600, Burst: 100},
		PerAgent: ratelimit.Limit{PerMinute: 60, Burst: 2}}
	sink := &memAudit{}
	p := pipeline.New(reg, grants, limiter, nil, sink, quiet)
	var got []string
	for _, tool := range []string{"nope", "nope", "nope", "echo"} {
		out := p.Run(context.Background(), call(tool, `{"q":"x"}`))
		got = append(got, string(out.Code)+"@"+out.Stage)
	}
	want := []string{"DENIED@grant", "DENIED@grant", "RATE_LIMITED@agent_rate_limit", "RATE_LIMITED@agent_rate_limit"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v want %v", got, want)
	}
	// Another agent has its own bucket.
	other := call("echo", `{"q":"x"}`)
	other.Agent = &pipeline.Agent{ID: "a2", Tenant: "acme"}
	if out := p.Run(context.Background(), other); out.Code != pipeline.Denied || out.Stage != "grant" {
		t.Fatalf("a2: %s at %s", out.Code, out.Stage)
	}

	t.Run("store down fails closed", func(t *testing.T) {
		broken := pipeline.Limiter{Store: brokenLimiter{}, Limit: ratelimit.Limit{PerMinute: 60, Burst: 5},
			PerAgent: ratelimit.Limit{PerMinute: 60, Burst: 5}}
		out := pipeline.New(reg, grants, broken, nil, &memAudit{}, quiet).Run(context.Background(), call("nope", `{}`))
		if out.Code != pipeline.Error || out.Stage != "agent_rate_limit" {
			t.Fatalf("got %s at %s", out.Code, out.Stage)
		}
	})
}

// CD-014/CD-026: refusals are summarised per tenant, agent, tool, decision and
// minute; every other outcome keeps a row each.
func TestRefusalsAreSummarised(t *testing.T) {
	reg := registry(t, nil)
	grants := fakeGrants{"acme/a1/echo": true}
	sink := &memAudit{}
	p := pipeline.New(reg, grants, pipeline.Limiter{Store: ratelimit.NewMemory(), Limit: ratelimit.Limit{PerMinute: 6000, Burst: 1000}},
		nil, sink, quiet)
	now := time.Date(2026, 12, 23, 10, 0, 5, 0, time.UTC)
	p.SetClock(func() time.Time { return now })
	run := func(tool, args string) pipeline.Outcome { return p.Run(context.Background(), call(tool, args)) }

	first := run("nope", `{}`)
	if first.Code != pipeline.Denied || first.Summarised || first.AuditID == 0 {
		t.Fatalf("first refusal: %+v", first)
	}
	for range 3 {
		again := run("nope", `{}`)
		if !again.Summarised || again.AuditID != first.AuditID {
			t.Fatalf("repeat refusal: summarised=%v id=%d want %d", again.Summarised, again.AuditID, first.AuditID)
		}
	}
	// Any unknown name counts in the same window: inventing names opens none.
	if out := run("nope_2", `{}`); !out.Summarised || out.AuditID != first.AuditID {
		t.Fatalf("other unknown name: %+v", out)
	}
	if n := sink.suppressed[first.AuditID]; n != 4 {
		t.Fatalf("suppressed %d, want 4", n)
	}
	// Another decision is its own window.
	invalid := run("echo", `{"q":""}`)
	if invalid.Code != pipeline.InvalidArgs || invalid.Summarised || invalid.AuditID == first.AuditID {
		t.Fatalf("first INVALID_ARGS: %+v", invalid)
	}
	// Allowed calls are never summarised.
	for range 3 {
		if out := run("echo", `{"q":"hi"}`); out.Code != pipeline.Allowed || out.Summarised {
			t.Fatalf("allowed call: %+v", out)
		}
	}
	// The next minute is a new window with a row of its own.
	now = now.Add(time.Minute)
	next := run("nope", `{}`)
	if next.Summarised || next.AuditID == first.AuditID {
		t.Fatalf("new window: %+v", next)
	}
	// Rows: DENIED, INVALID_ARGS, 3 ALLOWED, DENIED (new window).
	if len(sink.events) != 6 {
		t.Fatalf("%d audit rows, want 6", len(sink.events))
	}
}

// The real SQL: one statement upserts the window and writes its first row;
// concurrent first refusals write exactly one row between them.
func TestRefusalWindowsInPostgres(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	log := audit.New(pool)
	tenant := "pl_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	agent := "00000000-0000-4000-8000-" + fmt.Sprintf("%012x", time.Now().UnixNano()&0xffffffffffff)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM audit_refusal_counts WHERE tenant_id = $1`, tenant)
	})
	at := time.Date(2026, 12, 23, 10, 0, 30, 0, time.UTC)
	ev := audit.Event{TenantID: tenant, AgentID: agent, Tool: "lookup_user", Decision: "DENIED", Stage: "grant",
		StageUS: map[string]int64{"grant": 10}, TotalUS: 10}

	const n = 20
	type res struct {
		id    int64
		first bool
		err   error
	}
	results := make(chan res, n)
	for range n {
		go func() {
			id, first, err := log.WriteRefusal(ctx, ev, "lookup_user", at)
			results <- res{id, first, err}
		}()
	}
	firsts, ids := 0, map[int64]bool{}
	for range n {
		r := <-results
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.first {
			firsts++
		}
		ids[r.id] = true
	}
	if firsts != 1 || len(ids) != 1 {
		t.Fatalf("%d firsts, %d distinct ids", firsts, len(ids))
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE tenant_id = $1`, tenant).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("%d audit rows, want 1", rows)
	}
	events, _, err := log.List(ctx, tenant, audit.Filter{})
	if err != nil || len(events) != 1 || events[0].SuppressedCount != n-1 {
		t.Fatalf("list: %v %+v", err, events)
	}

	// The next window gets a new row; the old window's count is untouched.
	id2, first, err := log.WriteRefusal(ctx, ev, "lookup_user", at.Add(time.Minute))
	if err != nil || !first {
		t.Fatalf("new window: first=%v %v", first, err)
	}
	events, _, _ = log.List(ctx, tenant, audit.Filter{})
	if len(events) != 2 || events[0].ID != id2 || events[0].SuppressedCount != 0 || events[1].SuppressedCount != n-1 {
		t.Fatalf("after new window: %+v", events)
	}

	// The count table is the only mutable side, and only its count moves.
	if _, err := pool.Exec(ctx, `UPDATE audit_refusal_counts SET first_audit_id = 1 WHERE tenant_id = $1`, tenant); err == nil {
		t.Fatal("a window's audit row was re-pointed")
	}
	if _, err := pool.Exec(ctx, `UPDATE audit_refusal_counts SET suppressed_count = 0 WHERE tenant_id = $1`, tenant); err == nil {
		t.Fatal("a count went down")
	}
}

// A tool that panics is the gateway's ERROR at the execute stage, with its
// audit row, and the call fails closed; the metrics count it.
func TestPanickingToolStillAudits(t *testing.T) {
	reg := registry(t, func(context.Context, retrieval.Scope, json.RawMessage) (any, error) {
		panic("tool bug")
	})
	sink := &memAudit{}
	p := pipeline.New(reg, fakeGrants{"acme/a1/echo": true},
		pipeline.Limiter{Store: ratelimit.NewMemory(), Limit: ratelimit.Limit{PerMinute: 600, Burst: 10}}, nil, sink, quiet)
	panics := obs.Panics.Value("pipeline")
	errorsAtExecute := obs.ToolCalls.Value("ERROR", "execute")

	out := p.Run(context.Background(), call("echo", `{"q":"hi"}`))
	if out.Code != pipeline.Error || out.Stage != "execute" || out.Result != nil {
		t.Fatalf("got %s at %s, result %v", out.Code, out.Stage, out.Result)
	}
	if len(sink.events) != 1 || sink.events[0].Decision != "ERROR" || sink.events[0].Error == nil ||
		!strings.Contains(*sink.events[0].Error, "panic in execute stage: tool bug") {
		t.Fatalf("audit rows %+v", sink.events)
	}
	if obs.Panics.Value("pipeline") != panics+1 || obs.ToolCalls.Value("ERROR", "execute") != errorsAtExecute+1 {
		t.Fatal("panic or decision not counted")
	}
	if obs.StageSeconds.Count("execute") == 0 {
		t.Fatal("stage latency not observed")
	}
}

type panicStage struct{}

func (panicStage) Name() string { return "boom" }
func (panicStage) Run(context.Context, *pipeline.Call) pipeline.Decision {
	var m map[string]int
	m["x"]++ // a nil-map write: a real runtime panic, not a string
	return pipeline.Decision{}
}

// The same, against Postgres: the row is really written.
func TestRecoveredPanicWritesTheAuditRow(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := "pl_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	agent := "00000000-0000-4000-8000-" + fmt.Sprintf("%012x", time.Now().UnixNano()&0xffffffffffff)
	p := pipeline.NewWithStages([]pipeline.Stage{pipeline.Authenticate{}, pipeline.TenantScope{}, panicStage{}}, audit.New(pool), quiet)

	c := &pipeline.Call{Agent: &pipeline.Agent{ID: agent, Tenant: tenant}, Tool: "lookup_user", Args: json.RawMessage(`{"email":"a@b.c"}`), TraceID: "trace-panic"}
	out := p.Run(ctx, c)
	if out.Code != pipeline.Error || out.Stage != "boom" || out.AuditID == 0 {
		t.Fatalf("got %s at %s, audit %d", out.Code, out.Stage, out.AuditID)
	}
	var decision, stage, msg, trace string
	err := pool.QueryRow(ctx, `SELECT decision, stage, error, trace_id FROM audit_events WHERE id = $1 AND tenant_id = $2`,
		out.AuditID, tenant).Scan(&decision, &stage, &msg, &trace)
	if err != nil {
		t.Fatal(err)
	}
	if decision != "ERROR" || stage != "boom" || trace != "trace-panic" || !strings.Contains(msg, "panic in boom stage") {
		t.Fatalf("row: %s %s %q %s", decision, stage, msg, trace)
	}
}

type fakePolicies struct {
	p   pipeline.Policy
	ok  bool
	err error
}

func (f fakePolicies) ForCall(context.Context, string, string, string) (pipeline.Policy, bool, error) {
	return f.p, f.ok, f.err
}

// Stage 6 follows the workspace policy when there is one, the tool's risk
// when there is not, and never applies a policy to a system tool.
func TestRiskGatePolicies(t *testing.T) {
	ctx := context.Background()
	entry := func(risk string, system bool) *pipeline.Call {
		c := call("t", `{}`)
		c.Scope.Tenant = "acme"
		c.Entry = &tools.Entry{Tool: store.Tool{Name: "t", Risk: risk}, System: system}
		return c
	}
	t.Run("deny refuses", func(t *testing.T) {
		g := pipeline.RiskGate{Holds: &fakeHolds{}, Policies: fakePolicies{p: pipeline.Policy{Mode: pipeline.PolicyDeny}, ok: true}}
		if got := g.Run(ctx, entry("low", false)); got.Code != pipeline.Denied {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("allow lets a high-risk tool run", func(t *testing.T) {
		holds := &fakeHolds{}
		c := entry("high", false)
		g := pipeline.RiskGate{Holds: holds, Policies: fakePolicies{p: pipeline.Policy{Mode: pipeline.PolicyAllow}, ok: true}}
		if got := g.Run(ctx, c); got.Decided() || len(holds.reqs) != 0 || !c.PolicyAllowed {
			t.Fatalf("got %+v allowed=%v", got, c.PolicyAllowed)
		}
		c.Entry.Run = func(context.Context, retrieval.Scope, json.RawMessage) (any, error) { return "ran", nil }
		if got := (pipeline.Execute{}).Run(ctx, c); got.Decided() || c.Result != "ran" {
			t.Fatalf("execute after allow: %+v", got)
		}
	})
	t.Run("hold holds a low-risk tool with the policy's TTL", func(t *testing.T) {
		holds := &fakeHolds{}
		g := pipeline.RiskGate{Holds: holds, Policies: fakePolicies{p: pipeline.Policy{Mode: pipeline.PolicyHold, TTL: time.Minute}, ok: true}}
		c := entry("low", false)
		c.TraceURL, c.IdempotencyKey = "https://tb.example/r/1", "k1"
		if got := g.Run(ctx, c); got.Code != pipeline.PendingApproval || len(holds.reqs) != 1 ||
			holds.reqs[0].TTL != time.Minute || holds.reqs[0].TraceURL != c.TraceURL || holds.reqs[0].IdempotencyKey != "k1" {
			t.Fatalf("got %+v %+v", got, holds.reqs)
		}
	})
	t.Run("system tools ignore policies", func(t *testing.T) {
		g := pipeline.RiskGate{Holds: &fakeHolds{}, Policies: fakePolicies{p: pipeline.Policy{Mode: pipeline.PolicyDeny}, ok: true}}
		if got := g.Run(ctx, entry("low", true)); got.Decided() {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("an unreadable policy fails closed", func(t *testing.T) {
		g := pipeline.RiskGate{Holds: &fakeHolds{}, Policies: fakePolicies{err: errors.New("db down")}}
		if got := g.Run(ctx, entry("low", false)); got.Code != pipeline.Error {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("a reused idempotency key is invalid args", func(t *testing.T) {
		g := pipeline.RiskGate{Holds: &fakeHolds{err: pipeline.ErrIdempotencyConflict}}
		if got := g.Run(ctx, entry("high", false)); got.Code != pipeline.InvalidArgs {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("without a policy the risk decides", func(t *testing.T) {
		g := pipeline.RiskGate{Holds: &fakeHolds{}, Policies: fakePolicies{}}
		if got := g.Run(ctx, entry("low", false)); got.Decided() {
			t.Fatalf("low: %+v", got)
		}
		if got := g.Run(ctx, entry("high", false)); got.Code != pipeline.PendingApproval {
			t.Fatalf("high: %+v", got)
		}
	})
	// A high-risk tool still never runs at execute without the risk gate's say-so.
	c := entry("high", false)
	if got := (pipeline.Execute{}).Run(ctx, c); got.Code != pipeline.Error {
		t.Fatalf("execute without approval: %+v", got)
	}
}

// brokenCatalog can't say what any name means.
type brokenCatalog struct{ tools.Catalog }

func (brokenCatalog) Lookup(context.Context, string, string) (*tools.Entry, bool, error) {
	return nil, false, errors.New("db down")
}

// A failed lookup is the gateway's error: neither "no such tool" nor a pass.
func TestLookupFailureIsAnError(t *testing.T) {
	sink := &memAudit{}
	p := pipeline.New(brokenCatalog{registry(t, nil)}, fakeGrants{"acme/a1/echo": true},
		pipeline.Limiter{Store: ratelimit.NewMemory(), Limit: ratelimit.Limit{PerMinute: 60, Burst: 5}}, nil, sink, quiet)
	out := p.Run(context.Background(), call("echo", `{"q":"x"}`))
	if out.Code != pipeline.Error || out.Stage != "grant" || out.Result != nil {
		t.Fatalf("got %+v", out)
	}
}

// An allow policy was written for the definition a person reviewed.
func TestChangedToolIsHeldUnderAnAllowPolicy(t *testing.T) {
	for _, tc := range []struct {
		state, mode string
		want        pipeline.Code
	}{
		{store.ReviewOK, pipeline.PolicyAllow, ""},
		{store.ReviewNew, pipeline.PolicyAllow, ""},
		{store.ReviewChanged, pipeline.PolicyAllow, pipeline.PendingApproval},
		{store.ReviewChanged, pipeline.PolicyDeny, pipeline.Denied},
	} {
		c := call("github__search", `{}`)
		c.Entry = &tools.Entry{Tool: store.Tool{Name: "github__search", Risk: "high", ReviewState: tc.state, LiveHash: "h"}}
		gate := pipeline.RiskGate{Holds: &fakeHolds{}, Policies: fakePolicies{p: pipeline.Policy{Mode: tc.mode}, ok: true}}
		if got := gate.Run(context.Background(), c); got.Code != tc.want {
			t.Errorf("%s under %s: %q, want %q", tc.state, tc.mode, got.Code, tc.want)
		}
	}
}
