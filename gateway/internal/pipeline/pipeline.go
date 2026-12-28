// Package pipeline is the eight-stage path every MCP tool call takes:
//
//	1 authenticate  2 tenant scope  3 grant  4 validate args
//	5 rate limit    6 risk gate     7 execute  8 audit
//
// One file per stage. Stages 1 to 7 run in order and each returns a Decision;
// the first one that decides ends the call. Stage 5 has a per-agent half that
// runs before the grant stage (AgentLimiter), so refused calls are metered
// too. Stage 8 always runs, for allowed calls, denials and errors alike, and
// records how long every stage took; refusals are summarised per minute
// (audit.WriteRefusal).
package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"github.com/samanx10/conduit/gateway/internal/obs"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

// Code is a call's outcome. These strings are a cross-language contract: the
// audit table's CHECK constraint, the web app's lib/decisions.ts and the
// Python eval suites all use them verbatim.
type Code string

const (
	Allowed         Code = "ALLOWED"
	Denied          Code = "DENIED"
	InvalidArgs     Code = "INVALID_ARGS"
	RateLimited     Code = "RATE_LIMITED"
	PendingApproval Code = "PENDING_APPROVAL"
	Approved        Code = "APPROVED"
	Rejected        Code = "REJECTED"
	// Error is the gateway's own failure (a dependency was down). It fails
	// closed: the call does not run.
	Error Code = "ERROR"
)

// Refusal reports whether c is a refusal: the pipeline said no before the tool
// could run. Refusals are summarised in the audit log; every other outcome
// gets a row of its own.
func (c Code) Refusal() bool { return c == Denied || c == InvalidArgs || c == RateLimited }

// Decision is what a stage returns. The zero value means "carry on".
type Decision struct {
	Code   Code
	Reason string
	// Err is an internal error (logged, stored on the audit row, never sent
	// to the caller verbatim) or a tool-level error such as "not found".
	Err error
	// RetryAfter is set on RATE_LIMITED: how long until the call would be
	// allowed. The caller sees it as retry_after_ms (audit CBE-23).
	RetryAfter time.Duration
}

func (d Decision) Decided() bool { return d.Code != "" }

// Agent is a verified machine caller.
type Agent struct {
	ID     string
	Tenant string
	// Groups are the document ACL groups the agent reads as (agents.groups);
	// stage 2 puts them in the retrieval scope.
	Groups []string
	// KeyID is the MCP key the request used, empty for an agent token.
	KeyID string
}

// Call is one tools/call as it moves through the stages.
type Call struct {
	// Set at the HTTP edge (stage 1, see authenticate.go).
	Agent  *Agent
	AuthUS int64

	Tool    string
	Args    json.RawMessage
	TraceID string
	// From the request's _meta (contract K3), validated at the edge: a link
	// to the caller's own view of the run, who is calling (product, agent,
	// version), and a key that makes a resent high-risk call the same call.
	TraceURL       string
	Caller         json.RawMessage
	IdempotencyKey string

	// Filled in by the stages.
	Scope  retrieval.Scope
	Entry  *tools.Entry
	Result any
	// Hold is set by the risk gate when a high-risk call is parked.
	Hold *Hold
	// PolicyAllowed is set by the risk gate when a workspace policy lets a
	// high-risk tool run without a person (mode allow).
	PolicyAllowed bool
}

type Stage interface {
	Name() string
	Run(ctx context.Context, call *Call) Decision
}

type Outcome struct {
	Decision
	Stage  string
	Result any
	Hold   *Hold
	// AuditID is the call's audit row. For a refusal that was summarised it
	// is the row of the window's first refusal of the same kind
	// (Summarised), which counts this one.
	AuditID    int64
	Summarised bool
	StageUS    map[string]int64
	TotalUS    int64
}

type Pipeline struct {
	stages []Stage
	audit  Auditor
	holds  Holder
	log    *slog.Logger
	// known reports a tool name the workspace has (nil: every name). A
	// refusal of an unknown name is counted under audit.UnknownTool.
	known func(ctx context.Context, tenant, name string) bool
	now   func() time.Time
}

// New wires the stages in their fixed order. holds is where the risk gate
// parks high-risk calls; nil makes every high-risk call fail closed.
func New(catalog tools.Catalog, grants GrantChecker, limiter Limiter, holds Holder, auditor Auditor, log *slog.Logger) *Pipeline {
	stages := []Stage{Authenticate{}, TenantScope{}}
	if limiter.PerAgent.PerMinute > 0 {
		stages = append(stages, AgentLimiter{Store: limiter.Store, Limit: limiter.PerAgent})
	}
	stages = append(stages,
		Grant{Tools: catalog, Grants: grants},
		Validate{},
		limiter,
		RiskGate{Holds: holds, Policies: policiesOf(holds)},
		Execute{},
	)
	return &Pipeline{
		stages: stages,
		audit:  auditor,
		holds:  holds,
		log:    log,
		known: func(ctx context.Context, tenant, name string) bool {
			// A failed lookup counts as unknown: that only shares a count row.
			_, ok, err := catalog.Lookup(ctx, tenant, name)
			return err == nil && ok
		},
		now: time.Now,
	}
}

// NewWithStages is for tests that need to swap a stage.
func NewWithStages(stages []Stage, auditor Auditor, log *slog.Logger) *Pipeline {
	return &Pipeline{stages: stages, audit: auditor, log: log, now: time.Now}
}

// SetClock replaces the clock that picks a refusal's audit window (tests).
func (p *Pipeline) SetClock(now func() time.Time) { p.now = now }

// SetPolicies gives the risk gate the workspace approval policies
// (approvals.Policies). Without them every tool's risk decides.
func (p *Pipeline) SetPolicies(src PolicySource) {
	for i, st := range p.stages {
		if g, ok := st.(RiskGate); ok {
			g.Policies = src
			p.stages[i] = g
		}
	}
}

func (p *Pipeline) Run(ctx context.Context, call *Call) Outcome {
	start := time.Now()
	out := Outcome{StageUS: map[string]int64{}}
	for _, stage := range p.stages {
		t := time.Now()
		d := p.runStage(ctx, stage, call)
		us := time.Since(t).Microseconds()
		if _, ok := stage.(Authenticate); ok {
			// The token was verified at the edge; its time belongs to stage 1.
			us += call.AuthUS
		}
		out.StageUS[stage.Name()] = us
		if d.Decided() {
			out.Decision = d
			out.Stage = stage.Name()
			break
		}
	}
	if !out.Decided() {
		out.Decision = Decision{Code: Allowed}
		out.Stage = "execute"
	}
	if out.Code == Allowed && out.Err == nil {
		out.Result = call.Result
	}
	if out.Code == PendingApproval {
		out.Hold = call.Hold
	}
	out.TotalUS = time.Since(start).Microseconds() + call.AuthUS

	if out.Code == Error {
		p.log.ErrorContext(ctx, "tool call failed", "stage", out.Stage, "tool", call.Tool,
			"reason", out.Reason, "error", out.Err)
	}

	// Stage 8.
	t := time.Now()
	id, first, err := p.recordSafely(ctx, call, out)
	if err != nil {
		p.log.ErrorContext(ctx, "audit write failed; withholding the result", "error", err, "tool", call.Tool)
		if out.Hold != nil && out.Hold.Created {
			// The risk gate stored the call before this write failed. Left
			// alone it would sit in the inbox, approvable, with nothing in the
			// log saying an agent asked for it.
			p.cancelHold(ctx, call.Scope.Tenant, out.Hold.CallID)
		}
		// No audit row, no result: a governed call that left no trace did not happen.
		out.Decision = Decision{Code: Error, Reason: "audit unavailable", Err: err}
		out.Result = nil
		out.Hold = nil
	}
	out.AuditID = id
	out.Summarised = err == nil && !first
	out.StageUS["audit"] = time.Since(t).Microseconds()

	// A re-send that found a pending twin links too: if the request that
	// created the hold could not be linked, this one is the first audit row of
	// the call. LinkAudit only ever sets the link once.
	if out.Hold != nil && p.holds != nil {
		if err := p.holds.LinkAudit(context.WithoutCancel(ctx), call.Scope.Tenant, out.Hold.CallID, id); err != nil {
			// The hold and its audit row both exist; only the back-link is missing.
			p.log.ErrorContext(ctx, "link held call to its audit row", "error", err, "call_id", out.Hold.CallID)
		}
	}
	observe(out)
	return out
}

// runStage runs one stage. A panic in it is the gateway's error, decided by
// that stage: the call fails closed and still gets its audit row, so a bug in
// a tool or a stage is a visible ERROR in the log, not a dropped connection
// and a call nobody can account for.
func (p *Pipeline) runStage(ctx context.Context, stage Stage, call *Call) (d Decision) {
	defer func() {
		if v := recover(); v != nil {
			obs.Panics.Inc("pipeline")
			p.log.ErrorContext(ctx, "panic in pipeline stage", "stage", stage.Name(), "tool", call.Tool,
				"panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			d = Decision{Code: Error, Reason: "internal error", Err: fmt.Errorf("panic in %s stage: %v", stage.Name(), v)}
		}
	}()
	return stage.Run(ctx, call)
}

// recordSafely is record with a panic turned into a failed write, which
// withholds the result like any other audit failure.
func (p *Pipeline) recordSafely(ctx context.Context, call *Call, out Outcome) (id int64, first bool, err error) {
	defer func() {
		if v := recover(); v != nil {
			obs.Panics.Inc("pipeline")
			p.log.ErrorContext(ctx, "panic writing the audit row", "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			id, first, err = 0, false, fmt.Errorf("panic in audit: %v", v)
		}
	}()
	return p.record(ctx, call, out)
}

// observe feeds the call into the metrics: its decision and deciding stage,
// and how long each stage took.
func observe(out Outcome) {
	stage := out.Stage
	if stage == "" {
		stage = "none"
	}
	obs.ToolCalls.Inc(string(out.Code), stage)
	for name, us := range out.StageUS {
		obs.StageSeconds.Observe(float64(us)/1e6, name)
	}
	obs.CallSeconds.Observe(float64(out.TotalUS) / 1e6)
}

// HoldCanceler is a Holder that can withdraw a hold it just created. The
// approvals service is one; a Holder that is not leaves the hold in place.
type HoldCanceler interface {
	CancelHold(ctx context.Context, tenant, callID, reason string) error
}

func (p *Pipeline) cancelHold(ctx context.Context, tenant, callID string) {
	c, ok := p.holds.(HoldCanceler)
	if !ok {
		p.log.ErrorContext(ctx, "held call has no audit row and could not be withdrawn", "call_id", callID)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := c.CancelHold(ctx, tenant, callID, "audit unavailable"); err != nil {
		p.log.ErrorContext(ctx, "withdraw held call with no audit row", "error", err, "call_id", callID)
	}
}
