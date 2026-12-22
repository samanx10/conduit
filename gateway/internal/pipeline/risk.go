package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Stage 6: risk gate. A low-risk call carries on to execute. A high-risk call
// never executes here: the gate stores it, with its exact arguments, as a held
// call and returns PENDING_APPROVAL with the call's id. A person approves or
// rejects it in Conduit, and only then does the gateway run the stored
// arguments, once (internal/approvals, ADR-006).
//
// Without a place to hold the call the gate fails closed: a high-risk tool
// with no approval store does not run.

// HoldRequest is a high-risk call to park until a person decides.
type HoldRequest struct {
	Tenant  string
	AgentID string
	Tool    string
	Args    json.RawMessage
	TraceID string
}

// Hold is the parked call. Created is false when an identical call from the
// same agent was already pending: the agent gets that call's id again.
type Hold struct {
	CallID    string
	Created   bool
	ExpiresAt time.Time
}

type Holder interface {
	Hold(ctx context.Context, r HoldRequest) (Hold, error)
	// LinkAudit records the PENDING_APPROVAL audit row of the request that
	// created the hold. Called after stage 8.
	LinkAudit(ctx context.Context, tenant, callID string, auditID int64) error
}

type RiskGate struct {
	Holds Holder
}

func (RiskGate) Name() string { return "risk" }

func (g RiskGate) Run(ctx context.Context, call *Call) Decision {
	if call.Entry.Risk != "high" {
		return Decision{}
	}
	if g.Holds == nil {
		return Decision{Code: Error, Reason: "approvals unavailable", Err: errors.New("high-risk call with no approval store")}
	}
	h, err := g.Holds.Hold(ctx, HoldRequest{
		Tenant:  call.Scope.Tenant,
		AgentID: call.Agent.ID,
		Tool:    call.Tool,
		Args:    call.Args,
		TraceID: call.TraceID,
	})
	if err != nil {
		return Decision{Code: Error, Reason: "could not hold the call", Err: err}
	}
	call.Hold = &h
	reason := "held for human approval"
	if !h.Created {
		reason = "already held for human approval (same call)"
	}
	return Decision{Code: PendingApproval, Reason: reason}
}
