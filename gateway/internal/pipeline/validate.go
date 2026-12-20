package pipeline

import "context"

// Stage 4: validate args against the tool's JSON Schema, compiled once at
// startup from the registry (tools.NewRegistry).
type Validate struct{}

func (Validate) Name() string { return "validate" }

func (Validate) Run(_ context.Context, call *Call) Decision {
	if err := call.Entry.Validate(call.Args); err != nil {
		return Decision{Code: InvalidArgs, Reason: err.Error()}
	}
	return Decision{}
}
