package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/samanx10/conduit/gateway/internal/store"
)

// Stage 6: risk gate. What happens to a call here is decided by the
// workspace's approval policy for the tool (and agent), else by the tool's
// risk:
//
//	allow  carry on to execute (a low-risk tool's default)
//	hold   store the call, with its exact arguments, as a held call and
//	       return PENDING_APPROVAL with its id (a high-risk tool's default).
//	       A person approves or rejects it in Conduit, and only then does the
//	       gateway run the stored arguments, once (internal/approvals, ADR-006).
//	deny   refuse it (DENIED at stage risk)
//
// A tool whose upstream definition changed since a person reviewed it is held
// even under an allow policy: that policy was written for the old definition.
//
// System tools (get_call_status, withdraw_call) are never held or denied. A
// policy that can't be read fails the call closed, and so does a hold with no
// place to store it: a high-risk tool with no approval store does not run.

// Policy is a workspace's rule for one tool (and optionally one agent).
type Policy struct {
	Mode string // PolicyAllow, PolicyHold or PolicyDeny
	// TTL is how long a held call waits; 0 is the gateway default.
	TTL time.Duration
}

const (
	PolicyAllow = "allow"
	PolicyHold  = "hold"
	PolicyDeny  = "deny"
)

// PolicySource answers stage 6's question for one call (approvals.Policies).
// ok is false when no policy applies.
type PolicySource interface {
	ForCall(ctx context.Context, tenant, tool, agentID string) (p Policy, ok bool, err error)
}

// HoldRequest is a call to park until a person decides.
type HoldRequest struct {
	Tenant  string
	AgentID string
	Tool    string
	Args    json.RawMessage
	// SpecHash is the tool definition the call was made against; empty for a
	// built-in tool.
	SpecHash string
	TraceID  string
	// From _meta: shown to the person deciding, never used to decide.
	TraceURL string
	Caller   json.RawMessage
	// IdempotencyKey makes a resend with the same key the same call, in any
	// state; the same key with other arguments is ErrIdempotencyConflict.
	IdempotencyKey string
	// TTL overrides the gateway's default wait (a policy's ttl).
	TTL time.Duration
}

// ErrIdempotencyConflict: the key was already used for a different call.
var ErrIdempotencyConflict = errors.New("idempotency key already used for a different call")

// Hold is the parked call. Created is false when the agent already had this
// call: an identical one still pending, or one with the same idempotency key
// (Status then says where that one is).
type Hold struct {
	CallID    string
	Created   bool
	ExpiresAt time.Time
	// Status is the call's status now: "pending" unless an idempotency key
	// found an older call that was since decided.
	Status string
}

type Holder interface {
	Hold(ctx context.Context, r HoldRequest) (Hold, error)
	// LinkAudit records the PENDING_APPROVAL audit row of the request that
	// created the hold. Called after stage 8.
	LinkAudit(ctx context.Context, tenant, callID string, auditID int64) error
}

// policiesOf is the holder's policies, when it has them (approvals.Service
// answers from its Policies once SetPolicies is called).
func policiesOf(h Holder) PolicySource {
	if p, ok := h.(PolicySource); ok {
		return p
	}
	return nil
}

type RiskGate struct {
	Holds    Holder
	Policies PolicySource
}

func (RiskGate) Name() string { return "risk" }

func (g RiskGate) Run(ctx context.Context, call *Call) Decision {
	mode := PolicyAllow
	if call.Entry.Risk == "high" {
		mode = PolicyHold
	}
	var ttl time.Duration
	if g.Policies != nil && !call.Entry.System {
		p, ok, err := g.Policies.ForCall(ctx, call.Scope.Tenant, call.Tool, call.Agent.ID)
		if err != nil {
			return Decision{Code: Error, Reason: "approval policy unavailable", Err: err}
		}
		if ok {
			mode, ttl = p.Mode, p.TTL
		}
	}
	if mode == PolicyAllow && call.Entry.ReviewState == store.ReviewChanged {
		mode = PolicyHold
	}
	switch mode {
	case PolicyDeny:
		return Decision{Code: Denied, Reason: "denied by this workspace's approval policy"}
	case PolicyAllow:
		call.PolicyAllowed = call.Entry.Risk == "high"
		return Decision{}
	}
	if g.Holds == nil {
		return Decision{Code: Error, Reason: "approvals unavailable", Err: errors.New("held call with no approval store")}
	}
	h, err := g.Holds.Hold(ctx, HoldRequest{
		Tenant:         call.Scope.Tenant,
		AgentID:        call.Agent.ID,
		Tool:           call.Tool,
		Args:           call.Args,
		SpecHash:       call.Entry.LiveHash,
		TraceID:        call.TraceID,
		TraceURL:       call.TraceURL,
		Caller:         call.Caller,
		IdempotencyKey: call.IdempotencyKey,
		TTL:            ttl,
	})
	if errors.Is(err, ErrIdempotencyConflict) {
		return Decision{Code: InvalidArgs, Reason: "idempotency_key was already used for a different call"}
	}
	if err != nil {
		return Decision{Code: Error, Reason: "could not hold the call", Err: err}
	}
	if h.Status == "" {
		h.Status = "pending"
	}
	call.Hold = &h
	reason := "held for human approval"
	switch {
	case !h.Created && h.Status != "pending":
		reason = "this idempotency key's call is already " + h.Status + "; read it with get_call_status"
	case !h.Created:
		reason = "already held for human approval (same call)"
	}
	return Decision{Code: PendingApproval, Reason: reason}
}
