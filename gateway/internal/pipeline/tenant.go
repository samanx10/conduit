package pipeline

import (
	"context"

	"github.com/samanx10/conduit/gateway/internal/retrieval"
)

// Stage 2: tenant scope. The scope every later stage and the tool itself use
// is built from the verified token here and nowhere else. Nothing in the
// call's arguments can widen it.
//
// The agent's document groups (agents.groups, read by stage 1 from the agent
// row, never from the token or the arguments) go in too, so an agent reads a
// restricted document only when an admin gave it one of the document's
// groups (audit CPR-10). An agent with no groups reads unrestricted documents
// only, as before.
type TenantScope struct{}

func (TenantScope) Name() string { return "tenant" }

func (TenantScope) Run(_ context.Context, call *Call) Decision {
	if call.Agent == nil || call.Agent.Tenant == "" {
		return Decision{Code: Denied, Reason: "no tenant"}
	}
	call.Scope = retrieval.Scope{Tenant: call.Agent.Tenant, Groups: append([]string(nil), call.Agent.Groups...)}
	return Decision{}
}
