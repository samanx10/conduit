package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/samanx10/conduit/gateway/internal/audit"
	"github.com/samanx10/conduit/gateway/internal/notify"
	"github.com/samanx10/conduit/gateway/internal/pipeline"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

// Terminal states without anyone reading (CBE-08, CPR-18, XDX-05).
//
//   - The expirer marks pending calls whose time is up expired, with an
//     EXPIRED audit row and a call.expired notification, every interval. It
//     claims rows FOR UPDATE SKIP LOCKED, so any number of gateways can run
//     it and each call expires once.
//   - The sweeper marks an approved call whose run never recorded a result
//     (the gateway died after the decision, or mid-run) execution_unknown,
//     with an ERROR audit row (error EXECUTION_UNKNOWN), once it has been
//     quiet for unknownAfter. Nothing retries it: the tool may have acted.
//   - withdraw_call lets the agent take back its own pending call.

// sweepBatch bounds one expirer or sweeper statement.
const sweepBatch = 200

// DefaultUnknownAfter is how long an approved call may go without a recorded
// result before the sweeper calls its outcome unknown. Far longer than
// executeTimeout, so a run that is merely slow is never swept.
const DefaultUnknownAfter = 5 * time.Minute

// Run expires and sweeps every interval until ctx ends.
func (s *Service) Run(ctx context.Context, every, unknownAfter time.Duration) {
	if every <= 0 {
		every = 30 * time.Second
	}
	if unknownAfter <= executeTimeout {
		unknownAfter = DefaultUnknownAfter
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if n, err := s.ExpireDue(ctx); err != nil {
			if ctx.Err() == nil {
				s.log.Error("expire held calls", "error", err)
			}
		} else if n > 0 {
			s.log.Info("held calls expired", "count", n)
		}
		if n, err := s.SweepUnknown(ctx, unknownAfter); err != nil {
			if ctx.Err() == nil {
				s.log.Error("sweep unfinished runs", "error", err)
			}
		} else if n > 0 {
			s.log.Warn("approved calls with no recorded result marked execution_unknown", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ExpireDue expires every overdue pending call, in batches.
func (s *Service) ExpireDue(ctx context.Context) (int, error) {
	total := 0
	for {
		n, err := s.expire(ctx, overdue, nobodyDecided)
		total += n
		if err != nil || n < sweepBatch {
			return total, err
		}
	}
}

const (
	overdue       = `expires_at <= now()`
	nobodyDecided = "nobody decided before it expired"
)

// CloseTools ends the pending calls of tools the workspace no longer has:
// they could never run, so nobody should be asked about them.
func (s *Service) CloseTools(ctx context.Context, tenant string, names []string, why string) error {
	for {
		n, err := s.expire(ctx, `tenant_id = $1 AND tool_name = ANY($2)`, why, tenant, names)
		if err != nil || n < sweepBatch {
			return err
		}
	}
}

// expire marks up to sweepBatch pending calls matching cond (over tool_calls,
// with args) expired, each with its EXPIRED audit row, giving why, and its
// notifications, in one transaction.
func (s *Service) expire(ctx context.Context, cond, why string, args ...any) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `
		WITH due AS (
			SELECT id FROM tool_calls
			WHERE status = 'pending' AND `+cond+`
			ORDER BY expires_at LIMIT `+strconv.Itoa(sweepBatch)+`
			FOR UPDATE SKIP LOCKED)
		UPDATE tool_calls c SET status = 'expired', decided_at = now(),
			reason = CASE WHEN c.expires_at > now() THEN $`+strconv.Itoa(len(args)+1)+`::text END
		FROM due WHERE c.id = due.id
		RETURNING c.id::text, c.tenant_id`, append(args, why)...)
	if err != nil {
		return 0, err
	}
	type key struct{ id, tenant string }
	due, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (key, error) {
		var k key
		return k, r.Scan(&k.id, &k.tenant)
	})
	if err != nil {
		return 0, err
	}
	for _, k := range due {
		c, err := s.get(ctx, tx, k.tenant, k.id)
		if err != nil {
			return 0, err
		}
		ev := s.event(c, "EXPIRED", "approval", why, "", "")
		if _, err := audit.WriteWith(ctx, tx, ev); err != nil {
			return 0, err
		}
		if err := s.announce(ctx, tx, notify.EventExpired, c); err != nil {
			return 0, err
		}
	}
	return len(due), tx.Commit(ctx)
}

// SweepUnknown settles approved calls whose run has recorded nothing for
// longer than after: still executing (the run never finished), or approved
// and never started (the gateway died between the decision and the run).
func (s *Service) SweepUnknown(ctx context.Context, after time.Duration) (int, error) {
	total := 0
	for {
		n, err := s.sweepOnce(ctx, after)
		total += n
		if err != nil || n < sweepBatch {
			return total, err
		}
	}
}

func (s *Service) sweepOnce(ctx context.Context, after time.Duration) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ms := float64(after.Milliseconds())
	rows, err := tx.Query(ctx, `
		WITH due AS (
			SELECT id FROM tool_calls
			WHERE status IN ('approved', 'executing') AND executed_at IS NULL
			  AND COALESCE(execution_started_at, decided_at) <= now() - $1::double precision * interval '1 millisecond'
			ORDER BY decided_at LIMIT `+strconv.Itoa(sweepBatch)+`
			FOR UPDATE SKIP LOCKED)
		UPDATE tool_calls c SET status = 'execution_unknown'
		FROM due WHERE c.id = due.id
		RETURNING c.id::text, c.tenant_id`, ms)
	if err != nil {
		return 0, err
	}
	type key struct{ id, tenant string }
	due, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (key, error) {
		var k key
		return k, r.Scan(&k.id, &k.tenant)
	})
	if err != nil {
		return 0, err
	}
	for _, k := range due {
		c, err := s.get(ctx, tx, k.tenant, k.id)
		if err != nil {
			return 0, err
		}
		why := "approved, but the gateway stopped before it recorded a result"
		if c.ExecutionStartedAt == nil {
			why = "approved, but the gateway stopped before the call ran"
		}
		if err := s.writeUnknown(ctx, tx, c, why+"; the outcome is unknown, check the target system"); err != nil {
			return 0, err
		}
	}
	return len(due), tx.Commit(ctx)
}

// settleUnknown is the sweeper's verdict for one call, given at once when the
// run itself knows it can't say (the tool crashed).
func (s *Service) settleUnknown(ctx context.Context, c Call, why string, cause error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `
		UPDATE tool_calls SET status = 'execution_unknown'
		WHERE id = $1::uuid AND tenant_id = $2 AND status IN ('approved', 'executing') AND executed_at IS NULL`,
		c.ID, c.tenant)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("execution already recorded")
	}
	if cause != nil {
		s.log.Error("approved call crashed mid-run; outcome unknown", "error", cause, "call_id", c.ID)
	}
	if err := s.writeUnknown(ctx, tx, c, why+"; the outcome is unknown, check the target system"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Service) writeUnknown(ctx context.Context, tx pgx.Tx, c Call, why string) error {
	ev := s.event(c, string(pipeline.Error), "execute", why, "", "")
	code := CodeExecutionUnknown
	ev.Error = &code
	_, err := audit.WriteWith(ctx, tx, ev)
	return err
}

// Rerequest asks for a fresh decision on a call whose outcome is unknown: a
// new pending call with the same agent, tool and arguments, linked to the old
// one (retry_of). It needs a new approval like any other hold, and the agent
// sees it as retried_as on the old call. If the agent already has an
// identical call pending, that one is returned instead.
func (s *Service) Rerequest(ctx context.Context, tenant, id string, by Decider) (Call, error) {
	if tenant == "" {
		return Call{}, store.ErrNoTenant
	}
	if !ValidID(id) {
		return Call{}, ErrNotFound
	}
	old, err := s.get(ctx, s.pool, tenant, id)
	if err != nil {
		return Call{}, err
	}
	if old.Status != StatusExecutionUnknown {
		return old, ErrNotRetryable
	}
	entry, ok, err := s.catalog.Lookup(ctx, tenant, old.Tool)
	if err != nil {
		return Call{}, fmt.Errorf("tool lookup: %w", err)
	}
	if !ok {
		return old, ErrUnavailable
	}
	// A re-request is a new decision, so it is about the tool as it is now.
	spec := nullable(entry.LiveHash)
	granted, err := s.grants.HasGrant(ctx, tenant, old.AgentID, old.Tool)
	if err != nil {
		return Call{}, fmt.Errorf("grant check: %w", err)
	}
	if !granted {
		return old, ErrUnavailable
	}
	canon, hash, err := Canonical(old.Args)
	if err != nil {
		return Call{}, err
	}
	ttl := s.ttl
	if s.policies != nil {
		if p, ok, err := s.policies.ForCall(ctx, tenant, old.Tool, old.AgentID); err == nil && ok && p.TTL > 0 {
			ttl = p.TTL
		}
	}
	ctx = context.WithoutCancel(ctx)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Call{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var newID string
	err = tx.QueryRow(ctx, `
		INSERT INTO tool_calls (tenant_id, agent_id, tool_name, args, args_hash, trace_id, trace_url, caller,
			retry_of, expires_at, tool_spec_hash)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, now() + $10::double precision * interval '1 millisecond', $11)
		ON CONFLICT (tenant_id, agent_id, tool_name, args_hash, tool_spec_hash) WHERE status = 'pending' DO NOTHING
		RETURNING id::text`,
		tenant, old.AgentID, old.Tool, canon, hash, old.TraceID, old.TraceURL, nullJSON(old.Caller), old.ID,
		float64(ttl.Milliseconds()), spec).Scan(&newID)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = tx.Rollback(ctx)
		var twin string
		if err := s.pool.QueryRow(ctx, `
			SELECT id::text FROM tool_calls
			WHERE tenant_id = $1 AND agent_id = $2::uuid AND tool_name = $3 AND args_hash = $4 AND status = 'pending'
				AND tool_spec_hash IS NOT DISTINCT FROM $5`,
			tenant, old.AgentID, old.Tool, hash, spec).Scan(&twin); err != nil {
			return Call{}, fmt.Errorf("re-request: read twin: %w", err)
		}
		return s.get(ctx, s.pool, tenant, twin)
	}
	if err != nil {
		return Call{}, fmt.Errorf("re-request: %w", err)
	}
	fresh, err := s.get(ctx, tx, tenant, newID)
	if err != nil {
		return Call{}, err
	}
	ev := s.event(fresh, string(pipeline.PendingApproval), "approval",
		"re-requested by "+by.Label()+": the outcome of call "+old.ID+" is unknown", by.ID, by.Label())
	auditID, err := audit.WriteWith(ctx, tx, ev)
	if err != nil {
		return Call{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE tool_calls SET requested_audit_id = $3 WHERE id = $1::uuid AND tenant_id = $2`,
		newID, tenant, auditID); err != nil {
		return Call{}, err
	}
	fresh.RequestedAuditID = &auditID
	if err := s.announce(ctx, tx, notify.EventHeld, fresh); err != nil {
		return Call{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Call{}, err
	}
	return fresh, nil
}

// StatusView is what get_call_status and withdraw_call return to the agent
// that made the call. No decided_by: who approved is the workspace's
// business, not the agent's.
type StatusView struct {
	CallID string `json:"call_id"`
	Tool   string `json:"tool"`
	// Status: pending, approved, rejected, expired, withdrawn, executing or
	// execution_unknown.
	Status   string `json:"status"`
	Executed bool   `json:"executed"`
	// Final is true once nothing about the call will change again: rejected,
	// expired, withdrawn, execution_unknown, or approved and executed.
	Final  bool            `json:"final"`
	Result json.RawMessage `json:"result"`
	Error  *string         `json:"error"`
	// ErrorDetail says what Error means, e.g. that a REVOKED call never ran.
	ErrorDetail *string `json:"error_detail"`
	// StatusDetail explains executing, execution_unknown and withdrawn.
	StatusDetail *string    `json:"status_detail"`
	Reason       *string    `json:"reason"`
	RequestedAt  time.Time  `json:"requested_at"`
	ExpiresAt    time.Time  `json:"expires_at"`
	DecidedAt    *time.Time `json:"decided_at"`
	ExecutedAt   *time.Time `json:"executed_at"`
	// RetriedAs is the newest call a person re-requested this one as.
	RetriedAs *string `json:"retried_as"`
}

// PollState keys the poll in the audit log (pipeline.PollResult): a repeat
// poll that saw the same state counts into the first one's row.
func (v StatusView) PollState() (string, string) {
	state := v.Status
	if v.Executed {
		state += "+executed"
	}
	if v.RetriedAs != nil {
		state += "+retried"
	}
	return v.CallID, state
}

func (s *Service) statusView(ctx context.Context, tenant, agent, callID string) (StatusView, error) {
	var v StatusView
	var result []byte
	err := s.pool.QueryRow(ctx, `
		SELECT c.id, c.tool_name, `+effectiveStatus("c")+`, c.executed_at IS NOT NULL, c.result, c.error, c.reason,
			c.created_at, c.expires_at, CASE WHEN c.status = 'pending' AND c.expires_at <= now() THEN c.expires_at
			ELSE c.decided_at END, c.executed_at,
			(SELECT r.id::text FROM tool_calls r WHERE r.retry_of = c.id AND r.tenant_id = c.tenant_id ORDER BY r.seq DESC LIMIT 1)
		FROM tool_calls c WHERE c.id = $1::uuid AND c.tenant_id = $2 AND c.agent_id = $3::uuid`,
		callID, tenant, agent,
	).Scan(&v.CallID, &v.Tool, &v.Status, &v.Executed, &result, &v.Error, &v.Reason, &v.RequestedAt, &v.ExpiresAt,
		&v.DecidedAt, &v.ExecutedAt, &v.RetriedAs)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, tools.ErrNotFound
	}
	if err != nil {
		return v, err
	}
	if len(result) > 0 {
		v.Result = result
	}
	if v.Error != nil {
		if d, ok := errorDetails[*v.Error]; ok {
			v.ErrorDetail = &d
		} else if d, ok := tools.CodeDetails[*v.Error]; ok {
			v.ErrorDetail = &d
		}
	}
	if d, ok := statusDetails[v.Status]; ok {
		v.StatusDetail = &d
	}
	switch v.Status {
	case StatusRejected, StatusExpired, StatusWithdrawn, StatusExecutionUnknown:
		v.Final = true
	case StatusApproved:
		v.Final = v.Executed
	}
	return v, nil
}

func callerArgs(ctx context.Context, scope retrieval.Scope, raw json.RawMessage, into any) (string, error) {
	agent := tools.Caller(ctx)
	if scope.Tenant == "" || agent == "" {
		return "", retrieval.ErrNoTenant
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return "", err
	}
	if !ValidID(agent) {
		return "", tools.ErrNotFound
	}
	return agent, nil
}

// StatusTool is get_call_status, a system tool every agent has. It reads only
// the caller's own held calls in the caller's tenant: anything else, including
// another agent's call in the same tenant, is "not found".
func (s *Service) StatusTool() tools.Func {
	return func(ctx context.Context, scope retrieval.Scope, raw json.RawMessage) (any, error) {
		var args struct {
			CallID string `json:"call_id"`
		}
		agent, err := callerArgs(ctx, scope, raw, &args)
		if err != nil {
			return nil, err
		}
		if !ValidID(args.CallID) {
			return nil, tools.ErrNotFound
		}
		return s.statusView(ctx, scope.Tenant, agent, args.CallID)
	}
}

// StatusToolDef is get_call_status's registry entry (code only, no table row).
var StatusToolDef = store.Tool{
	Name: "get_call_status",
	Description: "Status of a call this agent made that was held for human approval (PENDING_APPROVAL). " +
		"Returns pending, approved, rejected, expired, withdrawn, executing or execution_unknown, and final=true " +
		"once it will not change again. Once an approved call has run: its stored result or error (REVOKED: the " +
		"agent lost access after the approval and the call did not run). execution_unknown: the gateway stopped " +
		"before recording what the tool did; do not retry it blindly. Only the agent that made the call can read it.",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"call_id":{"type":"string","minLength":36,"maxLength":36}},` +
		`"required":["call_id"],"additionalProperties":false}`),
	Risk: "low",
}

// WithdrawTool is withdraw_call (contract K3), a system tool every agent has:
// the agent takes back its own call while it still waits for a person, for
// example because the task that asked for it was cancelled. A pending call
// becomes withdrawn, with an audit row naming the agent as the actor and a
// call.withdrawn notification, and can no longer be approved. It is
// idempotent: a call that is already settled keeps its outcome and is
// returned as it is. Another agent's call, or an unknown id, is NOT_FOUND.
func (s *Service) WithdrawTool() tools.Func {
	return func(ctx context.Context, scope retrieval.Scope, raw json.RawMessage) (any, error) {
		var args struct {
			CallID string `json:"call_id"`
			Reason string `json:"reason"`
		}
		agent, err := callerArgs(ctx, scope, raw, &args)
		if err != nil {
			return nil, err
		}
		if !ValidID(args.CallID) {
			return nil, tools.ErrNotFound
		}
		reason := "withdrawn by the agent"
		if r := strings.TrimSpace(args.Reason); r != "" {
			reason += ": " + r
		}
		reason = clip(reason, 500)
		if err := s.withdraw(context.WithoutCancel(ctx), scope.Tenant, agent, args.CallID, reason); err != nil {
			return nil, err
		}
		return s.statusView(ctx, scope.Tenant, agent, args.CallID)
	}
}

func (s *Service) withdraw(ctx context.Context, tenant, agent, id, reason string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `
		UPDATE tool_calls SET status = 'withdrawn', decided_at = now(), reason = $4
		WHERE id = $1::uuid AND tenant_id = $2 AND agent_id = $3::uuid AND status = 'pending' AND expires_at > now()`,
		id, tenant, agent, reason)
	if err != nil {
		return fmt.Errorf("withdraw: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil // not this agent's, not pending, or not there: the read says which
	}
	c, err := s.get(ctx, tx, tenant, id)
	if err != nil {
		return err
	}
	actor := "agent:" + agent
	ev := s.event(c, "WITHDRAWN", "approval", reason, actor, "")
	if _, err := audit.WriteWith(ctx, tx, ev); err != nil {
		return err
	}
	if err := s.announce(ctx, tx, notify.EventWithdrawn, c); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// WithdrawToolDef is withdraw_call's registry entry (code only, no table row).
var WithdrawToolDef = store.Tool{
	Name: "withdraw_call",
	Description: "Withdraw a call this agent made that is still waiting for human approval (PENDING_APPROVAL), " +
		"for example because the task that asked for it was cancelled. It can then no longer be approved. " +
		"Returns the call's status (as get_call_status does); a call that was already decided keeps its outcome. " +
		"Only the agent that made the call can withdraw it.",
	InputSchema: json.RawMessage(`{"type":"object","properties":{` +
		`"call_id":{"type":"string","minLength":36,"maxLength":36},` +
		`"reason":{"type":"string","maxLength":500}},` +
		`"required":["call_id"],"additionalProperties":false}`),
	Risk: "low",
}
