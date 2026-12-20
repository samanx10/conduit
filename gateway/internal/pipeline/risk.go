package pipeline

import "context"

// Stage 6: risk gate. The seam for human approval.
//
// Phase 3 allows every call. Phase 4 turns a high-risk tool (reset_password)
// into a held call: insert a pending tool_calls row and return
// PendingApproval with its id, so execute never runs without a human.
type RiskGate struct{}

func (RiskGate) Name() string { return "risk" }

func (RiskGate) Run(_ context.Context, call *Call) Decision {
	switch call.Entry.Risk {
	case "high":
		// Phase 4: return Decision{Code: PendingApproval, ...}. No high-risk
		// tool is implemented yet, so nothing reaches this branch.
		return Decision{}
	default:
		return Decision{}
	}
}
