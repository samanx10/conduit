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
	"log/slog"
	"time"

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
}

func (d Decision) Decided() bool { return d.Code != "" }

// Agent is a verified machine caller.
type Agent struct {
	ID     string
	Tenant string
}

// Call is one tools/call as it moves through the stages.
type Call struct {
	// Set at the HTTP edge (stage 1, see authenticate.go).
	Agent  *Agent
	AuthUS int64

	Tool    string
	Args    json.RawMessage
	TraceID string

	// Filled in by the stages.
	Scope  retrieval.Scope
	Entry  *tools.Entry
	Result any
	// Hold is set by the risk gate when a high-risk call is parked.
	Hold *Hold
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
	// known reports a tool name the registry has (nil: every name). A
	// refusal of an unknown name is counted under audit.UnknownTool.
	known func(string) bool
	now   func() time.Time
}

// New wires the stages in their fixed order. holds is where the risk gate
// parks high-risk calls; nil makes every high-risk call fail closed.
func New(registry *tools.Registry, grants GrantChecker, limiter Limiter, holds Holder, auditor Auditor, log *slog.Logger) *Pipeline {
	stages := []Stage{Authenticate{}, TenantScope{}}
	if limiter.PerAgent.PerMinute > 0 {
		stages = append(stages, AgentLimiter{Store: limiter.Store, Limit: limiter.PerAgent})
	}
	stages = append(stages,
		Grant{Registry: registry, Grants: grants},
		Validate{},
		limiter,
		RiskGate{Holds: holds},
		Execute{},
	)
	return &Pipeline{
		stages: stages,
		audit:  auditor,
		holds:  holds,
		log:    log,
		known: func(name string) bool {
			_, ok := registry.Get(name)
			return ok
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

func (p *Pipeline) Run(ctx context.Context, call *Call) Outcome {
	start := time.Now()
	out := Outcome{StageUS: map[string]int64{}}
	for _, stage := range p.stages {
		t := time.Now()
		d := stage.Run(ctx, call)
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

	// Stage 8.
	t := time.Now()
	id, first, err := p.record(ctx, call, out)
	if err != nil {
		p.log.Error("audit write failed; withholding the result", "error", err, "tool", call.Tool)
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
			p.log.Error("link held call to its audit row", "error", err, "call_id", out.Hold.CallID)
		}
	}
	return out
}

// HoldCanceler is a Holder that can withdraw a hold it just created. The
// approvals service is one; a Holder that is not leaves the hold in place.
type HoldCanceler interface {
	CancelHold(ctx context.Context, tenant, callID, reason string) error
}

func (p *Pipeline) cancelHold(ctx context.Context, tenant, callID string) {
	c, ok := p.holds.(HoldCanceler)
	if !ok {
		p.log.Error("held call has no audit row and could not be withdrawn", "call_id", callID)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := c.CancelHold(ctx, tenant, callID, "audit unavailable"); err != nil {
		p.log.Error("withdraw held call with no audit row", "error", err, "call_id", callID)
	}
}
