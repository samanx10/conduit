package pipeline

import (
	"context"
	"errors"

	"github.com/samanx10/conduit/gateway/internal/tools"
)

// Stage 7: execute. The tool gets the scope built in stage 2 and arguments
// that passed stage 4. A "not found" is an allowed call with an empty answer;
// a CodedError is told to the caller by its code; anything else is the
// gateway's error and is not shown to the caller.
//
// A high-risk tool never runs here, even if a misconfigured pipeline skipped
// the risk gate: it runs only from an approval (internal/approvals), or when
// the risk gate applied a workspace policy that allows it (PolicyAllowed).
type Execute struct{}

func (Execute) Name() string { return "execute" }

func (Execute) Run(ctx context.Context, call *Call) Decision {
	if call.Entry.Risk == "high" && !call.PolicyAllowed {
		return Decision{Code: Error, Reason: "high-risk tool reached execute without an approval",
			Err: errors.New("risk gate bypassed")}
	}
	result, err := call.Entry.Run(tools.WithCaller(ctx, call.Agent.ID), call.Scope, call.Args)
	if errors.Is(err, tools.ErrNotFound) {
		return Decision{Code: Allowed, Reason: "not found", Err: err}
	}
	var coded tools.CodedError
	if errors.As(err, &coded) {
		return Decision{Code: Error, Reason: coded.ToolCode(), Err: err}
	}
	if err != nil {
		return Decision{Code: Error, Reason: "tool failed", Err: err}
	}
	call.Result = result
	return Decision{}
}
