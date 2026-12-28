package pipeline

import (
	"context"

	"github.com/samanx10/conduit/gateway/internal/tools"
)

// Stage 3: grant. The tool must exist, be enabled and implemented, and be
// granted to this agent in this tenant. Unknown and ungranted look the same
// to the caller (DENIED), so probing for tool names learns nothing.
//
// System tools (get_call_status) are the one exception: every agent has them,
// because an agent must always be able to ask about its own held calls. They
// still pass every other stage, and they only ever read the caller's own rows.
type GrantChecker interface {
	HasGrant(ctx context.Context, tenant, agentID, tool string) (bool, error)
}

type Grant struct {
	Tools  tools.Catalog
	Grants GrantChecker
}

func (Grant) Name() string { return "grant" }

func (g Grant) Run(ctx context.Context, call *Call) Decision {
	entry, ok, err := g.Tools.Lookup(ctx, call.Scope.Tenant, call.Tool)
	if err != nil {
		return Decision{Code: Error, Reason: "tool lookup failed", Err: err}
	}
	if !ok {
		return Decision{Code: Denied, Reason: "tool not granted"}
	}
	if entry.System {
		call.Entry = entry
		return Decision{}
	}
	granted, err := g.Grants.HasGrant(ctx, call.Scope.Tenant, call.Agent.ID, call.Tool)
	if err != nil {
		return Decision{Code: Error, Reason: "grant check failed", Err: err}
	}
	if !granted {
		return Decision{Code: Denied, Reason: "tool not granted"}
	}
	call.Entry = entry
	return Decision{}
}
