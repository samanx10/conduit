package pipeline

import "context"

// Stage 4: validate args against the tool's JSON Schema, compiled when
// the catalog loads it (tools.NewRegistry, tools.TenantCatalog).
type Validate struct{}

func (Validate) Name() string { return "validate" }

func (Validate) Run(_ context.Context, call *Call) Decision {
	if err := call.Entry.Validate(call.Args); err != nil {
		return Decision{Code: InvalidArgs, Reason: err.Error()}
	}
	return Decision{}
}
