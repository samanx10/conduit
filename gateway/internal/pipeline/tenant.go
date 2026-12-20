package pipeline

import (
	"context"

	"github.com/samanx10/conduit/gateway/internal/retrieval"
)

// Stage 2: tenant scope. The scope every later stage and the tool itself use
// is built from the verified token here and nowhere else. Nothing in the
// call's arguments can widen it.
type TenantScope struct{}

func (TenantScope) Name() string { return "tenant" }

func (TenantScope) Run(_ context.Context, call *Call) Decision {
	if call.Agent == nil || call.Agent.Tenant == "" {
		return Decision{Code: Denied, Reason: "no tenant"}
	}
	call.Scope = retrieval.Scope{Tenant: call.Agent.Tenant}
	return Decision{}
}
