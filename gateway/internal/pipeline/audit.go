package pipeline

import (
	"context"
	"encoding/json"
	"time"

	"github.com/samanx10/conduit/gateway/internal/audit"
)

// Stage 8: audit. Runs for every call that got past authentication (an
// unauthenticated request has no tenant to file it under and is a 401 at the
// edge). Arguments are redacted and capped before they are stored. A held
// call's row carries its call_id, so the request, the decision and the
// execution can be read together.
type Auditor interface {
	Write(ctx context.Context, e audit.Event) (int64, error)
}

func (p *Pipeline) record(ctx context.Context, call *Call, out Outcome) (int64, error) {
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
	}
	if call.TraceID != "" {
		e.TraceID = &call.TraceID
	}
	if out.Hold != nil {
		e.CallID = &out.Hold.CallID
	}
	// The audit write must not be lost because the caller hung up mid-call.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return p.audit.Write(ctx, e)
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
