// Package approvals holds high-risk tool calls until a person decides, and runs
// an approved call exactly as it was requested, at most once (ADR-006).
//
//   - Hold (pipeline stage 6) stores the call's exact arguments as a pending
//     tool_calls row. An identical re-send by the same agent while it is
//     pending gets the same call_id.
//   - Decide is a conditional UPDATE … WHERE status = 'pending' AND
//     expires_at > now(): of any number of concurrent approvals and
//     rejections, exactly one changes the row and only that one proceeds. The
//     decision and its audit row commit together.
//   - On approve the winner runs the tool with the stored arguments (never
//     anything the approver sends) and records the result once, again with
//     its audit row in the same transaction. Right before it runs, the grant,
//     tool and agent are checked again under lock: a revoke that committed
//     after the decision stops the call (error REVOKED, audit DENIED).
//   - Expiry is lazy: a pending row past expires_at is marked expired whenever
//     the tenant's calls are read or decided, and the decide UPDATE itself
//     refuses it.
//
// A trigger in the database (00030_approvals.sql) enforces the status machine
// and the write-once fields as well, so a bug here can't approve twice.
package approvals

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/samanx10/conduit/gateway/internal/audit"
	"github.com/samanx10/conduit/gateway/internal/pipeline"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

const (
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusRejected = "rejected"
	StatusExpired  = "expired"

	// DefaultTTL is how long a held call waits for a person (APPROVAL_TTL).
	DefaultTTL = 24 * time.Hour
	// maxResultBytes caps what a held call stores of its tool's result.
	maxResultBytes = 64 << 10
	// executeTimeout bounds the one run of an approved call.
	executeTimeout = 30 * time.Second

	// Tool-level error codes stored on an executed call (what the agent sees).
	codeNotFound    = "NOT_FOUND"
	codeInternal    = "INTERNAL"
	codeUnavailable = "UNAVAILABLE"
	// codeRevoked: approved, but before it ran the agent was revoked, lost
	// the grant, or the tool was disabled. The tool did not run.
	codeRevoked = "REVOKED"
)

// errorDetails explain the stored error codes to the agent (get_call_status).
var errorDetails = map[string]string{
	codeNotFound:    "the tool ran and found nothing",
	codeInternal:    "the tool ran and failed",
	codeUnavailable: "the tool was no longer available when the approved call was due to run; it did not run",
	codeRevoked: "the agent was revoked, or lost the grant for this tool, after the approval and before the call ran; " +
		"it did not run",
}

var (
	ErrNotFound = errors.New("no such held call")
	// ErrDecided: the call is no longer pending (approved, rejected or expired).
	ErrDecided = errors.New("held call already decided")
	// ErrUnavailable: approving would run a tool the agent no longer holds.
	ErrUnavailable = errors.New("tool no longer granted or available")
)

// Call is a held call as the admin API returns it. Args are exact: the person
// deciding sees precisely what will run.
type Call struct {
	ID               string          `json:"call_id"`
	AgentID          string          `json:"agent_id"`
	AgentName        *string         `json:"agent_name"`
	Tool             string          `json:"tool"`
	Args             json.RawMessage `json:"args"`
	TraceID          *string         `json:"trace_id"`
	RequestedAuditID *int64          `json:"requested_audit_id"`
	Status           string          `json:"status"`
	DecidedBy        *string         `json:"decided_by"`
	DecidedAt        *time.Time      `json:"decided_at"`
	Reason           *string         `json:"reason"`
	ExecutedAt       *time.Time      `json:"executed_at"`
	Result           json.RawMessage `json:"result"`
	Error            *string         `json:"error"`
	RequestedAt      time.Time       `json:"requested_at"`
	ExpiresAt        time.Time       `json:"expires_at"`
	seq              int64
	tenant           string
}

type Service struct {
	pool     *pgxpool.Pool
	registry *tools.Registry
	grants   pipeline.GrantChecker
	ttl      time.Duration
	log      *slog.Logger
	// beforeExecute runs between the decision's commit and the execution's
	// check (tests use it to commit a revoke in exactly that gap).
	beforeExecute func()
}

func New(pool *pgxpool.Pool, registry *tools.Registry, grants pipeline.GrantChecker, ttl time.Duration, log *slog.Logger) *Service {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	return &Service{pool: pool, registry: registry, grants: grants, ttl: ttl, log: log}
}

var _ pipeline.Holder = (*Service)(nil)

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ValidID reports whether id can be a call_id; anything else is "not found".
func ValidID(id string) bool { return uuidPattern.MatchString(id) }

// Canonical returns args as canonical JSON (object keys sorted, numbers kept
// as written) and its sha256, the idempotency key of a held call.
func Canonical(args json.RawMessage) (json.RawMessage, string, error) {
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, "", fmt.Errorf("args: %w", err)
	}
	canon, err := json.Marshal(v)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(canon)
	return canon, hex.EncodeToString(sum[:]), nil
}

// Hold parks a high-risk call (pipeline stage 6).
func (s *Service) Hold(ctx context.Context, r pipeline.HoldRequest) (pipeline.Hold, error) {
	canon, hash, err := Canonical(r.Args)
	if err != nil {
		return pipeline.Hold{}, err
	}
	var trace *string
	if r.TraceID != "" {
		trace = &r.TraceID
	}
	// Three tries: between the insert that found a pending twin and the read
	// of that twin, a person may have decided it. Then a fresh hold is right.
	for range 3 {
		// An expired twin must not block a fresh hold.
		if _, err := s.pool.Exec(ctx, `
			UPDATE tool_calls SET status = 'expired', decided_at = now()
			WHERE tenant_id = $1 AND agent_id = $2::uuid AND tool_name = $3 AND args_hash = $4
			  AND status = 'pending' AND expires_at <= now()`,
			r.Tenant, r.AgentID, r.Tool, hash); err != nil {
			return pipeline.Hold{}, fmt.Errorf("hold: expire: %w", err)
		}
		h := pipeline.Hold{Created: true}
		err := s.pool.QueryRow(ctx, `
			INSERT INTO tool_calls (tenant_id, agent_id, tool_name, args, args_hash, trace_id, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, now() + $7::double precision * interval '1 millisecond')
			ON CONFLICT (tenant_id, agent_id, tool_name, args_hash) WHERE status = 'pending' DO NOTHING
			RETURNING id, expires_at`,
			r.Tenant, r.AgentID, r.Tool, canon, hash, trace, float64(s.ttl.Milliseconds()),
		).Scan(&h.CallID, &h.ExpiresAt)
		if err == nil {
			return h, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return pipeline.Hold{}, fmt.Errorf("hold: insert: %w", err)
		}
		// A new statement sees the twin the conflicting insert committed.
		h.Created = false
		err = s.pool.QueryRow(ctx, `
			SELECT id, expires_at FROM tool_calls
			WHERE tenant_id = $1 AND agent_id = $2::uuid AND tool_name = $3 AND args_hash = $4 AND status = 'pending'`,
			r.Tenant, r.AgentID, r.Tool, hash,
		).Scan(&h.CallID, &h.ExpiresAt)
		if err == nil {
			return h, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return pipeline.Hold{}, fmt.Errorf("hold: read twin: %w", err)
		}
	}
	return pipeline.Hold{}, errors.New("hold: identical call kept changing state")
}

func (s *Service) LinkAudit(ctx context.Context, tenant, callID string, auditID int64) error {
	if !ValidID(callID) {
		return ErrNotFound
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE tool_calls SET requested_audit_id = $3
		WHERE id = $1::uuid AND tenant_id = $2 AND requested_audit_id IS NULL`, callID, tenant, auditID)
	return err
}

var _ pipeline.HoldCanceler = (*Service)(nil)

// CancelHold withdraws a hold whose request left no audit row: stage 8 failed
// after the risk gate stored the call. Nobody decided it, so it becomes
// expired, with the reason. Only a pending call that no audit row links to is
// touched; a re-send that was audited keeps it.
func (s *Service) CancelHold(ctx context.Context, tenant, callID, reason string) error {
	if !ValidID(callID) {
		return ErrNotFound
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE tool_calls SET status = 'expired', decided_at = now(), reason = $3
		WHERE id = $1::uuid AND tenant_id = $2 AND status = 'pending' AND requested_audit_id IS NULL`,
		callID, tenant, reason)
	if err != nil {
		return fmt.Errorf("cancel hold: %w", err)
	}
	return nil
}

// expireDue marks the tenant's overdue pending calls expired. Lazy expiry:
// it runs before every read and decision, so nobody sees a stale "pending".
func (s *Service) expireDue(ctx context.Context, tenant string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE tool_calls SET status = 'expired', decided_at = now()
		WHERE tenant_id = $1 AND status = 'pending' AND expires_at <= now()`, tenant)
	if err != nil {
		return fmt.Errorf("expire held calls: %w", err)
	}
	return nil
}

const callColumns = `c.id, c.seq, c.tenant_id, c.agent_id, a.name, c.tool_name, c.args, c.trace_id, c.requested_audit_id,
	c.status, c.decided_by, c.decided_at, c.reason, c.executed_at, c.result, c.error, c.created_at, c.expires_at`

const callFrom = ` FROM tool_calls c LEFT JOIN agents a ON a.id = c.agent_id AND a.tenant_id = c.tenant_id`

func scanCall(row pgx.Row) (Call, error) {
	var c Call
	var args, result []byte
	err := row.Scan(&c.ID, &c.seq, &c.tenant, &c.AgentID, &c.AgentName, &c.Tool, &args, &c.TraceID, &c.RequestedAuditID,
		&c.Status, &c.DecidedBy, &c.DecidedAt, &c.Reason, &c.ExecutedAt, &result, &c.Error, &c.RequestedAt, &c.ExpiresAt)
	if err != nil {
		return c, err
	}
	c.Args = args
	if len(result) > 0 {
		c.Result = result
	}
	return c, nil
}

// Filter for List. Status is one of the four statuses, "decided" (anything
// but pending) or "" for all.
type Filter struct {
	Status string
	Cursor int64
	Limit  int
}

var ErrBadFilter = errors.New("bad filter")

// List reads one tenant's held calls, newest first, keyset-paginated, and the
// number still pending.
func (s *Service) List(ctx context.Context, tenant string, f Filter) (calls []Call, next string, pending int, err error) {
	if tenant == "" {
		return nil, "", 0, store.ErrNoTenant
	}
	if err := s.expireDue(ctx, tenant); err != nil {
		return nil, "", 0, err
	}
	limit := f.Limit
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	where := `c.tenant_id = $1`
	switch f.Status {
	case "":
	case "decided":
		where += ` AND c.status <> 'pending'`
	case StatusPending, StatusApproved, StatusRejected, StatusExpired:
		where += ` AND c.status = '` + f.Status + `'`
	default:
		return nil, "", 0, ErrBadFilter
	}
	args := []any{tenant}
	if f.Cursor > 0 {
		args = append(args, f.Cursor)
		where += ` AND c.seq < $` + strconv.Itoa(len(args))
	}
	args = append(args, limit+1)
	rows, err := s.pool.Query(ctx, `SELECT `+callColumns+callFrom+` WHERE `+where+
		` ORDER BY c.seq DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, "", 0, fmt.Errorf("list held calls: %w", err)
	}
	calls, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Call, error) { return scanCall(r) })
	if err != nil {
		return nil, "", 0, fmt.Errorf("list held calls: %w", err)
	}
	if len(calls) > limit {
		calls = calls[:limit]
		next = strconv.FormatInt(calls[len(calls)-1].seq, 10)
	}
	if err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM tool_calls WHERE tenant_id = $1 AND status = 'pending'`, tenant).Scan(&pending); err != nil {
		return nil, "", 0, fmt.Errorf("count held calls: %w", err)
	}
	return calls, next, pending, nil
}

// Get reads one held call of the tenant.
func (s *Service) Get(ctx context.Context, tenant, id string) (Call, error) {
	if tenant == "" {
		return Call{}, store.ErrNoTenant
	}
	if !ValidID(id) {
		return Call{}, ErrNotFound
	}
	if err := s.expireDue(ctx, tenant); err != nil {
		return Call{}, err
	}
	return s.get(ctx, tenant, id)
}

func (s *Service) get(ctx context.Context, tenant, id string) (Call, error) {
	c, err := scanCall(s.pool.QueryRow(ctx, `SELECT `+callColumns+callFrom+` WHERE c.id = $1::uuid AND c.tenant_id = $2`, id, tenant))
	if errors.Is(err, pgx.ErrNoRows) {
		return Call{}, ErrNotFound
	}
	return c, err
}

// Decide approves or rejects a pending call, exactly once. by is the person
// (the human token's subject). On approve the stored call runs before Decide
// returns, and the returned Call carries its result. A call that is no longer
// pending comes back with ErrDecided and its current state.
func (s *Service) Decide(ctx context.Context, tenant, id string, approve bool, by, reason string) (Call, error) {
	if tenant == "" {
		return Call{}, store.ErrNoTenant
	}
	if !ValidID(id) {
		return Call{}, ErrNotFound
	}
	if err := s.expireDue(ctx, tenant); err != nil {
		return Call{}, err
	}
	current, err := s.get(ctx, tenant, id)
	if err != nil {
		return Call{}, err
	}
	if current.Status != StatusPending {
		return current, ErrDecided
	}
	if approve {
		// Approving runs the tool as the agent. If the agent has since lost
		// the grant (or the tool is gone), refuse; the person can reject.
		// This is the quick answer; the check that holds is repeated, with
		// locks, inside the decision's transaction below.
		if _, ok := s.registry.Get(current.Tool); !ok {
			return current, ErrUnavailable
		}
		granted, err := s.grants.HasGrant(ctx, tenant, current.AgentID, current.Tool)
		if err != nil {
			return Call{}, fmt.Errorf("grant check: %w", err)
		}
		if !granted {
			return current, ErrUnavailable
		}
	}

	status, code := StatusRejected, pipeline.Rejected
	if approve {
		status, code = StatusApproved, pipeline.Approved
	}
	var why *string
	if reason != "" {
		why = &reason
	}
	// The decision and its audit row commit together, or not at all.
	ctx = context.WithoutCancel(ctx)
	start := time.Now()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Call{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if approve {
		// Lock the grant, the tool and the agent until the decision commits.
		// A revoke, grant delete or tool disable that commits first leaves no
		// row here (FOR SHARE re-reads a row a concurrent writer changed); one
		// that starts later waits for this decision. A plain EXISTS in the
		// UPDATE would not be enough under READ COMMITTED.
		var one int
		err := tx.QueryRow(ctx, `
			SELECT 1 FROM grants g
				JOIN tools t ON t.name = g.tool_name
				JOIN agents a ON a.id = g.agent_id
			WHERE g.tenant_id = $1 AND g.agent_id = $2::uuid AND g.tool_name = $3
				AND t.enabled AND a.revoked_at IS NULL
			FOR SHARE OF g, t, a`, tenant, current.AgentID, current.Tool).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return current, ErrUnavailable
		}
		if err != nil {
			return Call{}, fmt.Errorf("grant check: %w", err)
		}
	}
	var won bool
	err = tx.QueryRow(ctx, `
		UPDATE tool_calls SET status = $3, decided_by = $4, decided_at = now(), reason = $5
		WHERE id = $1::uuid AND tenant_id = $2 AND status = 'pending' AND expires_at > now()
		RETURNING true`, id, tenant, status, by, why).Scan(&won)
	if errors.Is(err, pgx.ErrNoRows) {
		// Someone else decided first, or it expired a moment ago.
		_ = tx.Rollback(ctx)
		if err := s.expireDue(ctx, tenant); err != nil {
			return Call{}, err
		}
		now, err := s.get(ctx, tenant, id)
		if err != nil {
			return Call{}, err
		}
		return now, ErrDecided
	}
	if err != nil {
		return Call{}, fmt.Errorf("decide: %w", err)
	}
	decisionReason := status + " by " + by
	if reason != "" {
		decisionReason += ": " + reason
	}
	ev := s.event(current, string(code), "approval", decisionReason, by)
	ev.StageUS = map[string]int64{"approval": time.Since(start).Microseconds()}
	ev.TotalUS = ev.StageUS["approval"]
	if _, err := audit.WriteWith(ctx, tx, ev); err != nil {
		return Call{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Call{}, fmt.Errorf("decide: commit: %w", err)
	}

	if approve {
		if s.beforeExecute != nil {
			s.beforeExecute()
		}
		if err := s.execute(ctx, current, by); err != nil {
			s.log.Error("approved call executed but its result was not recorded", "error", err, "call_id", id)
			c, _ := s.get(ctx, tenant, id)
			return c, fmt.Errorf("record execution: %w", err)
		}
	}
	return s.get(ctx, tenant, id)
}

// execute runs the stored call once and records the outcome once. It is only
// reached by the one Decide that moved the row to approved. A crash between
// that commit and this record leaves an approved call with no executed_at:
// it is never run again automatically (at most once, ADR-006).
func (s *Service) execute(ctx context.Context, c Call, by string) error {
	start := time.Now()
	if why, err := s.stillAllowed(ctx, c); err != nil {
		return err
	} else if why != "" {
		return s.recordRevoked(ctx, c, by, why, time.Since(start).Microseconds())
	}
	var (
		result  json.RawMessage
		errCode *string
		runErr  error
		code    = pipeline.Allowed
		reason  = "executed after approval by " + by
	)
	entry, ok := s.registry.Get(c.Tool)
	if !ok {
		e := codeUnavailable
		errCode, runErr, code, reason = &e, errors.New("tool no longer available"), pipeline.Error, "tool unavailable at execution"
	} else {
		runCtx, cancel := context.WithTimeout(tools.WithCaller(ctx, c.AgentID), executeTimeout)
		out, err := entry.Run(runCtx, retrieval.Scope{Tenant: c.tenant}, c.Args)
		cancel()
		switch {
		case errors.Is(err, tools.ErrNotFound):
			e := codeNotFound
			errCode, runErr, reason = &e, err, "executed after approval by "+by+": not found"
		case err != nil:
			e := codeInternal
			errCode, runErr, code, reason = &e, err, pipeline.Error, "tool failed after approval"
		default:
			result = capResult(out)
		}
	}
	us := time.Since(start).Microseconds()

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `
		UPDATE tool_calls SET executed_at = now(), result = $3, error = $4
		WHERE id = $1::uuid AND tenant_id = $2 AND status = 'approved' AND executed_at IS NULL`,
		c.ID, c.tenant, result, errCode)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("execution already recorded")
	}
	ev := s.event(c, string(code), "execute", reason, by)
	if runErr != nil {
		msg := runErr.Error()
		ev.Error = &msg
	}
	ev.StageUS = map[string]int64{"execute": us}
	ev.TotalUS = us
	if _, err := audit.WriteWith(ctx, tx, ev); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// stillAllowed checks, right before the approved call runs, that the agent is
// still active and still holds an enabled grant for the tool. It returns why
// not ("" when it may run).
//
// The check reads the grant, tool and agent rows FOR SHARE, like the one in
// Decide. Revoking an agent and disabling a tool UPDATE those rows and
// deleting a grant DELETEs one, and each of those takes a row lock that
// conflicts with FOR SHARE: a revoke still in flight is waited for and then
// seen, and a revoke that committed after the decision (and before this
// check) leaves no row, so the call does not run.
//
// What remains: the locks are released when this check commits, before the
// tool starts. They are not held while the tool runs, because that would keep
// a pooled connection and the revoke waiting for up to executeTimeout. So a
// revoke that commits after this check, while the tool runs, does not stop
// that one run: a started tool can't be cancelled. The window is from this
// commit to the end of the run (milliseconds for the built-in tools, at most
// executeTimeout).
func (s *Service) stillAllowed(ctx context.Context, c Call) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var one int
	err = tx.QueryRow(ctx, `
		SELECT 1 FROM grants g
			JOIN tools t ON t.name = g.tool_name
			JOIN agents a ON a.id = g.agent_id
		WHERE g.tenant_id = $1 AND g.agent_id = $2::uuid AND g.tool_name = $3
			AND t.enabled AND a.revoked_at IS NULL
		FOR SHARE OF g, t, a`, c.tenant, c.AgentID, c.Tool).Scan(&one)
	if err == nil {
		return "", tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("execution grant check: %w", err)
	}
	// Which one went, for the audit reason. Read without locks: the answer
	// is already "do not run".
	var revoked, granted, enabled bool
	err = tx.QueryRow(ctx, `
		SELECT
			NOT EXISTS (SELECT 1 FROM agents WHERE id = $2::uuid AND tenant_id = $1 AND revoked_at IS NULL),
			EXISTS (SELECT 1 FROM grants WHERE tenant_id = $1 AND agent_id = $2::uuid AND tool_name = $3),
			EXISTS (SELECT 1 FROM tools WHERE name = $3 AND enabled)`,
		c.tenant, c.AgentID, c.Tool).Scan(&revoked, &granted, &enabled)
	switch {
	case err != nil:
		return "", fmt.Errorf("execution grant check: %w", err)
	case revoked:
		return "agent revoked before execution", nil
	case !granted:
		return "grant removed before execution", nil
	case !enabled:
		return "tool disabled before execution", nil
	default:
		// Back between the two reads (a re-grant): still refuse. The person
		// approved under the old grant, and the call was stopped once.
		return "grant changed before execution", nil
	}
}

// recordRevoked settles an approved call that may no longer run: executed_at
// is set (the execution step is over, so pollers stop) with error REVOKED and
// no result, and the execution audit row is DENIED at stage execute, the same
// code stage 3 gives a call without a grant. The person's APPROVED row stays
// as it is; this row says why nothing ran.
func (s *Service) recordRevoked(ctx context.Context, c Call, by, why string, us int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	code := codeRevoked
	tag, err := tx.Exec(ctx, `
		UPDATE tool_calls SET executed_at = now(), error = $3
		WHERE id = $1::uuid AND tenant_id = $2 AND status = 'approved' AND executed_at IS NULL`,
		c.ID, c.tenant, code)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("execution already recorded")
	}
	ev := s.event(c, string(pipeline.Denied), "execute", why+" (approved by "+by+"; did not run)", by)
	ev.Error = &code
	ev.StageUS = map[string]int64{"execute": us}
	ev.TotalUS = us
	if _, err := audit.WriteWith(ctx, tx, ev); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Service) event(c Call, decision, stage, reason, actor string) audit.Event {
	callID := c.ID
	e := audit.Event{
		TenantID: c.tenant,
		AgentID:  c.AgentID,
		Tool:     c.Tool,
		Args:     audit.Redact(c.Args),
		Decision: decision,
		Stage:    stage,
		Reason:   &reason,
		TraceID:  c.TraceID,
		CallID:   &callID,
		Actor:    &actor,
	}
	return e
}

func capResult(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`{"_unencodable":true}`)
	}
	if len(b) > maxResultBytes {
		b, _ = json.Marshal(map[string]any{"_truncated": true, "_bytes": len(b)})
	}
	return b
}

// StatusView is what get_call_status returns to the agent that made the call.
// No decided_by: who approved is the workspace's business, not the agent's.
type StatusView struct {
	CallID   string          `json:"call_id"`
	Tool     string          `json:"tool"`
	Status   string          `json:"status"`
	Executed bool            `json:"executed"`
	Result   json.RawMessage `json:"result"`
	Error    *string         `json:"error"`
	// ErrorDetail says what Error means, e.g. that a REVOKED call never ran.
	ErrorDetail *string    `json:"error_detail"`
	Reason      *string    `json:"reason"`
	RequestedAt time.Time  `json:"requested_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	DecidedAt   *time.Time `json:"decided_at"`
	ExecutedAt  *time.Time `json:"executed_at"`
}

// StatusTool is get_call_status, a system tool every agent has. It reads only
// the caller's own held calls in the caller's tenant: anything else, including
// another agent's call in the same tenant, is "not found".
func (s *Service) StatusTool() tools.Func {
	return func(ctx context.Context, scope retrieval.Scope, raw json.RawMessage) (any, error) {
		agent := tools.Caller(ctx)
		if scope.Tenant == "" || agent == "" {
			return nil, retrieval.ErrNoTenant
		}
		var args struct {
			CallID string `json:"call_id"`
		}
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, err
		}
		if !ValidID(args.CallID) || !ValidID(agent) {
			return nil, tools.ErrNotFound
		}
		if err := s.expireDue(ctx, scope.Tenant); err != nil {
			return nil, err
		}
		var v StatusView
		var result []byte
		err := s.pool.QueryRow(ctx, `
			SELECT id, tool_name, status, executed_at IS NOT NULL, result, error, reason, created_at, expires_at, decided_at, executed_at
			FROM tool_calls WHERE id = $1::uuid AND tenant_id = $2 AND agent_id = $3::uuid`,
			args.CallID, scope.Tenant, agent,
		).Scan(&v.CallID, &v.Tool, &v.Status, &v.Executed, &result, &v.Error, &v.Reason, &v.RequestedAt, &v.ExpiresAt,
			&v.DecidedAt, &v.ExecutedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, tools.ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		if len(result) > 0 {
			v.Result = result
		}
		if v.Error != nil {
			if d, ok := errorDetails[*v.Error]; ok {
				v.ErrorDetail = &d
			}
		}
		return v, nil
	}
}

// StatusToolDef is get_call_status's registry entry (code only, no table row).
var StatusToolDef = store.Tool{
	Name: "get_call_status",
	Description: "Status of a call this agent made that was held for human approval (PENDING_APPROVAL). " +
		"Returns pending, approved, rejected or expired; once an approved call has run, its stored result " +
		"or error (REVOKED: the agent lost access after the approval and the call did not run). " +
		"Only the agent that made the call can read it.",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"call_id":{"type":"string","minLength":36,"maxLength":36}},` +
		`"required":["call_id"],"additionalProperties":false}`),
	Risk: "low",
}
