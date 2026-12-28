package pipeline

import (
	"context"
	"encoding/json"
	"time"

	"github.com/samanx10/conduit/gateway/internal/audit"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

// Stage 8: audit. Runs for every call that got past authentication (an
// unauthenticated request has no tenant to file it under and is a 401 at the
// edge). Arguments are redacted and capped before they are stored. A held
// call's row carries its call_id, so the request, the decision and the
// execution can be read together.
//
// Allowed, held and failed calls get a row each. A refusal (Code.Refusal) is
// summarised: the first one per tenant, agent, tool and decision in a minute
// gets a full row and the rest of that minute only count into it, so a
// looping agent can't fill the log (CD-014). The call still reports an audit
// id: that row's.
type Auditor interface {
	Write(ctx context.Context, e audit.Event) (int64, error)
	// WriteRefusal returns the window's audit row id and whether this call
	// wrote it (audit.Log.WriteRefusal).
	WriteRefusal(ctx context.Context, e audit.Event, toolKey string, at time.Time) (int64, bool, error)
}

// record returns the audit row's id and whether this call wrote that row
// (false only for a summarised refusal).
func (p *Pipeline) record(ctx context.Context, call *Call, out Outcome) (int64, bool, error) {
	e := audit.Event{
		Tool:     call.Tool,
		Args:     audit.Redact(call.Args),
		Decision: string(out.Code),
		Stage:    out.Stage,
		StageUS:  out.StageUS,
		TotalUS:  out.TotalUS,
	}
	if out.Code == InvalidArgs && call.Entry != nil {
		// Arguments that failed validation may carry keys the tool does not
		// have, holding anything at all: store only the schema's own keys.
		e.Args = audit.RedactKeep(call.Args, schemaKeys(call.Entry.InputSchema))
	}
	if call.Agent != nil {
		e.AgentID = call.Agent.ID
		e.TenantID = call.Agent.Tenant
	}
	if out.Reason != "" {
		e.Reason = &out.Reason
	}
	if out.Err != nil {
		msg := out.Err.Error()
		e.Error = &msg
	} else if r, ok := call.Result.(*tools.MCPResult); ok && r.IsError {
		msg := tools.UpstreamToolError
		e.Error = &msg
	}
	if call.TraceID != "" {
		e.TraceID = &call.TraceID
	}
	if call.TraceURL != "" {
		e.TraceURL = &call.TraceURL
	}
	if len(call.Caller) > 0 {
		e.Caller = call.Caller
	}
	if out.Hold != nil {
		e.CallID = &out.Hold.CallID
	}
	// A status poll (get_call_status, withdraw_call) is filed under the call
	// it reads. An agent polling a call whose state has not changed gets one
	// row per state; later identical polls only count into it (XDX-14).
	var poll Poll
	if r, ok := call.Result.(PollResult); ok && out.Code == Allowed && out.Err == nil {
		poll.CallID, poll.State = r.PollState()
		if poll.CallID != "" {
			e.CallID = &poll.CallID
			poll.State = call.Tool + ":" + poll.State
		}
	}
	// The audit write must not be lost because the caller hung up mid-call.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if out.Code.Refusal() && out.Err == nil && e.TenantID != "" {
		key := call.Tool
		if p.known != nil && !p.known(ctx, e.TenantID, key) {
			key = audit.UnknownTool
		}
		return p.audit.WriteRefusal(ctx, e, key, p.now())
	}
	if pw, ok := p.audit.(PollWriter); ok && poll.CallID != "" && e.TenantID != "" {
		return pw.WritePoll(ctx, e, poll.CallID, poll.State)
	}
	id, err := p.audit.Write(ctx, e)
	return id, true, err
}

// PollResult is a tool result that reports on a held call: get_call_status's
// and withdraw_call's (approvals.StatusView). State is what the poll saw.
type PollResult interface {
	PollState() (callID, state string)
}

// Poll is a status poll's key in the audit log.
type Poll struct{ CallID, State string }

// PollWriter is an Auditor that collapses repeated identical polls
// (audit.Log.WritePoll). It returns the state's audit row id and whether this
// call wrote it.
type PollWriter interface {
	WritePoll(ctx context.Context, e audit.Event, callID, state string) (int64, bool, error)
}

// schemaKeys is the set of top-level properties a tool's input schema names.
// A schema that can't be read names none, so nothing unknown is stored.
func schemaKeys(schema json.RawMessage) map[string]bool {
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	_ = json.Unmarshal(schema, &s)
	keys := make(map[string]bool, len(s.Properties))
	for k := range s.Properties {
		keys[k] = true
	}
	return keys
}
