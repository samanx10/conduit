// Package approvals holds tool calls until a person decides, and runs an
// approved call exactly as it was requested, at most once (ADR-006).
//
//   - Hold (pipeline stage 6) stores the call's exact arguments as a pending
//     tool_calls row. An identical re-send by the same agent while it is
//     pending gets the same call_id, and so does any re-send with the same
//     idempotency key.
//   - Decide is a conditional UPDATE … WHERE status = 'pending' AND
//     expires_at > now(): of any number of concurrent approvals and
//     rejections, exactly one changes the row and only that one proceeds. The
//     decision, its audit row and its notifications commit together.
//   - On approve the winner checks the grant, tool and agent again under lock
//     and, in the same transaction, marks the call executing; then it runs the
//     tool with the stored arguments (never anything the approver sends) and
//     records the result once, with its audit row. A revoke that committed
//     after the decision stops the call (error REVOKED, audit DENIED).
//   - Every call ends in a terminal state without anyone reading it
//     (lifecycle.go): a background expirer marks overdue pending calls
//     expired with an EXPIRED audit row, a sweeper marks a run the gateway
//     never finished execution_unknown, and the agent can withdraw its own
//     pending call (withdraw_call). Reads compute "effectively expired" in
//     SQL, so they never write.
//
// A trigger in the database (00030, 00130) enforces the status machine and
// the write-once fields as well, so a bug here can't approve twice.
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
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/samanx10/conduit/gateway/internal/audit"
	"github.com/samanx10/conduit/gateway/internal/notify"
	"github.com/samanx10/conduit/gateway/internal/pipeline"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

const (
	StatusPending          = "pending"
	StatusApproved         = "approved"
	StatusRejected         = "rejected"
	StatusExpired          = "expired"
	StatusWithdrawn        = "withdrawn"
	StatusExecuting        = "executing"
	StatusExecutionUnknown = "execution_unknown"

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
	// CodeToolChanged: approved, but before it ran the tool's definition
	// changed, so what was approved is not what would run. It did not run.
	CodeToolChanged = "TOOL_CHANGED"
	// codeToolError: the tool ran and says it failed; result has what it said.
	codeToolError = "TOOL_ERROR"
	// CodeExecutionUnknown is the audit error of a run that never recorded
	// its result.
	CodeExecutionUnknown = "EXECUTION_UNKNOWN"
)

// errorDetails explain the stored error codes to the agent (get_call_status).
var errorDetails = map[string]string{
	codeNotFound:    "the tool ran and found nothing",
	codeInternal:    "the tool ran and failed",
	codeUnavailable: "the tool was no longer available when the approved call was due to run; it did not run",
	codeRevoked: "the agent was revoked, or lost the grant for this tool, after the approval and before the call ran; " +
		"it did not run",
	CodeToolChanged: "the tool's definition changed after the approval and before the call ran; it did not run. " +
		"Call it again to ask about the new definition",
	codeToolError: "the tool ran and reported an error; see result",
}

// statusDetails explain the states an agent can't read from the fields alone.
var statusDetails = map[string]string{
	StatusExecuting: "approved and running now; poll again",
	StatusExecutionUnknown: "approved, but the gateway stopped before it recorded what the tool did, so the outcome " +
		"is unknown. It will not be retried; check the target system. A person can re-request it as a new call",
	StatusWithdrawn: "withdrawn by the agent before anyone decided; it never ran",
}

var (
	ErrNotFound = errors.New("no such held call")
	// ErrDecided: the call is no longer pending (approved, rejected, expired,
	// withdrawn, or past that).
	ErrDecided = errors.New("held call already decided")
	// ErrUnavailable: approving would run a tool the agent no longer holds.
	ErrUnavailable   = errors.New("tool no longer granted or available")
	ErrRunnerOffline = errors.New("the local runner is offline")
	// ErrSelfApproval: the policy for this tool needs someone other than the
	// person who created the agent.
	ErrSelfApproval = errors.New("the agent's creator may not approve this call")
	// ErrToolChanged: the tool's definition is not the one the call was made
	// against, so approving would run something else.
	ErrToolChanged = errors.New("the tool changed since this call was made")
	// ErrNotRetryable: only a call whose outcome is unknown can be re-requested.
	ErrNotRetryable = errors.New("only a call whose outcome is unknown can be re-requested")
)

// Decider is the person deciding a call: the human token's subject, and the
// name and email from its claims, stored for display.
type Decider struct {
	ViaSlack bool
	ID       string
	Name     string
	Email    string
	// Person is who the decider acts for when that isn't ID: the creator of
	// the admin API key deciding (auth.Principal.Person). The self-approval
	// check compares it with the agent's creator.
	Person string
}

// person is who the self-approval check compares with the agent's creator.
func (d Decider) person() string {
	if d.Person != "" {
		return d.Person
	}
	return d.ID
}

// Label is how the audit log names the decider: the name, else the email,
// else the id.
func (d Decider) Label() string {
	for _, v := range []string{d.Name, d.Email} {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return d.ID
}

// Call is a held call as the admin API returns it. Args are exact: the person
// deciding sees precisely what will run.
type Call struct {
	ID               string          `json:"call_id"`
	AgentID          string          `json:"agent_id"`
	AgentName        *string         `json:"agent_name"`
	AgentCreatedBy   *string         `json:"agent_created_by"`
	Tool             string          `json:"tool"`
	ToolDescription  string          `json:"tool_description"`
	ToolRisk         string          `json:"tool_risk"`
	Args             json.RawMessage `json:"args"`
	TraceID          *string         `json:"trace_id"`
	TraceURL         *string         `json:"trace_url"`
	Caller           json.RawMessage `json:"caller"`
	RequestedAuditID *int64          `json:"requested_audit_id"`
	// Status is the effective state: a pending call past its expiry reads
	// expired even before the expirer has written it.
	Status             string          `json:"status"`
	DecidedBy          *string         `json:"decided_by"`
	DecidedByName      *string         `json:"decided_by_name"`
	DecidedByEmail     *string         `json:"decided_by_email"`
	DecidedAt          *time.Time      `json:"decided_at"`
	Reason             *string         `json:"reason"`
	ExecutionStartedAt *time.Time      `json:"execution_started_at"`
	ExecutedAt         *time.Time      `json:"executed_at"`
	Result             json.RawMessage `json:"result"`
	Error              *string         `json:"error"`
	RequestedAt        time.Time       `json:"requested_at"`
	ExpiresAt          time.Time       `json:"expires_at"`
	// RetryOf is the call this one re-requests; RetriedAs its newest re-request.
	RetryOf   *string `json:"retry_of"`
	RetriedAs *string `json:"retried_as"`
	// SelfApprovalBlocked is per caller, set by the API (never stored): this
	// pending call was made by the caller's own agent and the workspace
	// requires another admin, so Approve would be refused. The web app
	// disables the button up front with the reason.
	SelfApprovalBlocked bool `json:"self_approval_blocked"`
	seq                 int64
	tenant              string
	specHash            string
}

// Notifier announces a change in the transaction that makes it (notify.Service).
type Notifier interface {
	Enqueue(ctx context.Context, tx pgx.Tx, event string, c notify.Call) error
}

type Service struct {
	CheckAvailable func(context.Context, string, string, string) (bool, error)
	pool           *pgxpool.Pool
	catalog        tools.Catalog
	grants         pipeline.GrantChecker
	ttl            time.Duration
	log            *slog.Logger
	notifier       Notifier
	policies       *Policies
	// beforeExecute runs between the decision's commit and the execution's
	// check (tests use it to commit a revoke in exactly that gap).
	beforeExecute func()
	// duringExecute runs after the call is marked executing and before the
	// tool starts (tests use it to stop the run there, as a crash would).
	duringExecute func()
}

func New(pool *pgxpool.Pool, catalog tools.Catalog, grants pipeline.GrantChecker, ttl time.Duration, log *slog.Logger) *Service {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	return &Service{pool: pool, catalog: catalog, grants: grants, ttl: ttl, log: log}
}

// SetNotifier makes every hold, decision, expiry and withdrawal enqueue its
// notifications in its own transaction.
func (s *Service) SetNotifier(n Notifier) { s.notifier = n }

// SetPolicies makes Decide enforce require_distinct_from_creator.
func (s *Service) SetPolicies(p *Policies) { s.policies = p }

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

func nullable(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

func nullJSON(v json.RawMessage) any {
	if len(v) == 0 {
		return nil
	}
	return v
}

// Hold parks a call (pipeline stage 6).
func (s *Service) Hold(ctx context.Context, r pipeline.HoldRequest) (pipeline.Hold, error) {
	canon, hash, err := Canonical(r.Args)
	if err != nil {
		return pipeline.Hold{}, err
	}
	ttl := s.ttl
	if r.TTL > 0 {
		ttl = r.TTL
	}
	// Three tries: between the insert that found a twin and the read of that
	// twin, a person may have decided it. Then a fresh hold is right.
	for range 3 {
		if r.IdempotencyKey != "" {
			h, found, err := s.byIdempotencyKey(ctx, r, hash)
			if err != nil || found {
				return h, err
			}
		}
		// An expired twin must not block a fresh hold: expire it now, with
		// its audit row, rather than wait for the expirer.
		if _, err := s.expire(ctx, overdue+` AND tenant_id = $1 AND agent_id = $2::uuid AND tool_name = $3 AND args_hash = $4`,
			nobodyDecided, r.Tenant, r.AgentID, r.Tool, hash); err != nil {
			return pipeline.Hold{}, fmt.Errorf("hold: expire: %w", err)
		}
		h := pipeline.Hold{Created: true, Status: StatusPending}
		err := s.pool.QueryRow(ctx, `
			INSERT INTO tool_calls (tenant_id, agent_id, tool_name, args, args_hash, trace_id, trace_url, caller,
				idempotency_key, expires_at, tool_spec_hash)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, now() + $10::double precision * interval '1 millisecond', $11)
			ON CONFLICT (tenant_id, agent_id, tool_name, args_hash, tool_spec_hash) WHERE status = 'pending' DO NOTHING
			RETURNING id, expires_at`,
			r.Tenant, r.AgentID, r.Tool, canon, hash, nullable(r.TraceID), nullable(r.TraceURL), nullJSON(r.Caller),
			nullable(r.IdempotencyKey), float64(ttl.Milliseconds()), nullable(r.SpecHash),
		).Scan(&h.CallID, &h.ExpiresAt)
		if err == nil {
			return h, nil
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "tool_calls_idempotency" {
			continue // a concurrent send with the same key won; read it next round
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return pipeline.Hold{}, fmt.Errorf("hold: insert: %w", err)
		}
		// A new statement sees the twin the conflicting insert committed.
		h.Created = false
		err = s.pool.QueryRow(ctx, `
			SELECT id, expires_at FROM tool_calls
			WHERE tenant_id = $1 AND agent_id = $2::uuid AND tool_name = $3 AND args_hash = $4 AND status = 'pending'
				AND tool_spec_hash IS NOT DISTINCT FROM $5`,
			r.Tenant, r.AgentID, r.Tool, hash, nullable(r.SpecHash),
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

// byIdempotencyKey finds the agent's call with r's key. The same key with a
// different tool or arguments is a conflict, not a new call.
func (s *Service) byIdempotencyKey(ctx context.Context, r pipeline.HoldRequest, hash string) (pipeline.Hold, bool, error) {
	var h pipeline.Hold
	var tool, gotHash string
	err := s.pool.QueryRow(ctx, `
		SELECT id, expires_at, tool_name, args_hash, `+effectiveStatus("tool_calls")+`
		FROM tool_calls WHERE tenant_id = $1 AND agent_id = $2::uuid AND idempotency_key = $3`,
		r.Tenant, r.AgentID, r.IdempotencyKey).Scan(&h.CallID, &h.ExpiresAt, &tool, &gotHash, &h.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return h, false, nil
	}
	if err != nil {
		return h, false, fmt.Errorf("hold: idempotency key: %w", err)
	}
	if tool != r.Tool || gotHash != hash {
		return h, true, pipeline.ErrIdempotencyConflict
	}
	return h, true, nil
}

// LinkAudit records the request's audit row on the call, once, and with it
// announces the hold: a call is "held" for the inbox and the channels only
// once its request is in the log.
func (s *Service) LinkAudit(ctx context.Context, tenant, callID string, auditID int64) error {
	if !ValidID(callID) {
		return ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `
		UPDATE tool_calls SET requested_audit_id = $3
		WHERE id = $1::uuid AND tenant_id = $2 AND requested_audit_id IS NULL`, callID, tenant, auditID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		c, err := s.get(ctx, tx, tenant, callID)
		if err != nil {
			return err
		}
		if c.Status == StatusPending {
			if err := s.announce(ctx, tx, notify.EventHeld, c); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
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

// effectiveStatus is the call's status as a reader should see it: a pending
// call whose time is up is expired, whether or not the expirer has run.
func effectiveStatus(alias string) string {
	return `CASE WHEN ` + alias + `.status = 'pending' AND ` + alias + `.expires_at <= now() THEN 'expired' ELSE ` +
		alias + `.status END`
}

// agent_created_by is the person behind the agent (store.AgentCreatorSQL):
// for an agent made with an admin API key, the key's creator.
const callColumns = `c.id, c.seq, c.tenant_id, c.agent_id, a.name, ` + store.AgentCreatorSQL + `, c.tool_name, c.args, c.trace_id,
	c.trace_url, c.caller, c.requested_audit_id, ` + `CASE WHEN c.status = 'pending' AND c.expires_at <= now() THEN 'expired' ELSE c.status END` + `,
	c.decided_by, c.decided_by_name, c.decided_by_email, c.decided_at, c.reason, c.execution_started_at, c.executed_at,
	c.result, c.error, c.created_at, c.expires_at, c.retry_of,
	(SELECT r.id FROM tool_calls r WHERE r.retry_of = c.id AND r.tenant_id = c.tenant_id ORDER BY r.seq DESC LIMIT 1),
	COALESCE(c.tool_spec_hash, ''), COALESCE(t.description, ''), CASE WHEN t.id IS NULL THEN '' ELSE ` + store.ToolRiskSQL + ` END`

// The tool comes from the same query, not the catalog: these rows are read
// inside transactions, where a second connection could wait for the pool.
const callFrom = ` FROM tool_calls c LEFT JOIN agents a ON a.id = c.agent_id AND a.tenant_id = c.tenant_id
	LEFT JOIN tools t ON t.name = c.tool_name AND (t.tenant_id IS NULL OR t.tenant_id = c.tenant_id)`

func (s *Service) scanCall(row pgx.Row) (Call, error) {
	var c Call
	var args, result, caller []byte
	err := row.Scan(&c.ID, &c.seq, &c.tenant, &c.AgentID, &c.AgentName, &c.AgentCreatedBy, &c.Tool, &args, &c.TraceID,
		&c.TraceURL, &caller, &c.RequestedAuditID, &c.Status, &c.DecidedBy, &c.DecidedByName, &c.DecidedByEmail,
		&c.DecidedAt, &c.Reason, &c.ExecutionStartedAt, &c.ExecutedAt, &result, &c.Error, &c.RequestedAt, &c.ExpiresAt,
		&c.RetryOf, &c.RetriedAs, &c.specHash, &c.ToolDescription, &c.ToolRisk)
	if err != nil {
		return c, err
	}
	c.Args = args
	if len(result) > 0 {
		c.Result = result
	}
	if len(caller) > 0 {
		c.Caller = caller
	}
	if c.Status == StatusExpired && c.DecidedAt == nil {
		at := c.ExpiresAt
		c.DecidedAt = &at
	}
	return c, nil
}

// Filter for List. Status is one of the statuses, "decided" (anything that
// is no longer waiting) or "" for all. AgentID and Tool narrow it further.
type Filter struct {
	Status  string
	AgentID string
	Tool    string
	Cursor  int64
	Limit   int
}

var ErrBadFilter = errors.New("bad filter")

const (
	isPending = `(c.status = 'pending' AND c.expires_at > now())`
	isExpired = `(c.status = 'expired' OR (c.status = 'pending' AND c.expires_at <= now()))`
)

// List reads one tenant's held calls, newest first, keyset-paginated, and the
// number still pending.
func (s *Service) List(ctx context.Context, tenant string, f Filter) (calls []Call, next string, pending int, err error) {
	if tenant == "" {
		return nil, "", 0, store.ErrNoTenant
	}
	limit := f.Limit
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	where := []string{`c.tenant_id = $1`}
	args := []any{tenant}
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args))))
	}
	switch f.Status {
	case "":
	case "decided":
		where = append(where, `NOT `+isPending)
	case StatusPending:
		where = append(where, isPending)
	case StatusExpired:
		where = append(where, isExpired)
	case StatusApproved, StatusRejected, StatusWithdrawn, StatusExecuting, StatusExecutionUnknown:
		add(`c.status = ?`, f.Status)
	default:
		return nil, "", 0, ErrBadFilter
	}
	if f.AgentID != "" {
		if !ValidID(f.AgentID) {
			return []Call{}, "", 0, s.countInto(ctx, tenant, &pending)
		}
		add(`c.agent_id = ?::uuid`, f.AgentID)
	}
	if f.Tool != "" {
		add(`c.tool_name = ?`, f.Tool)
	}
	if f.Cursor > 0 {
		add(`c.seq < ?`, f.Cursor)
	}
	args = append(args, limit+1)
	rows, err := s.pool.Query(ctx, `SELECT `+callColumns+callFrom+` WHERE `+strings.Join(where, " AND ")+
		` ORDER BY c.seq DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, "", 0, fmt.Errorf("list held calls: %w", err)
	}
	calls, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Call, error) { return s.scanCall(r) })
	if err != nil {
		return nil, "", 0, fmt.Errorf("list held calls: %w", err)
	}
	if len(calls) > limit {
		calls = calls[:limit]
		next = strconv.FormatInt(calls[len(calls)-1].seq, 10)
	}
	if err := s.countInto(ctx, tenant, &pending); err != nil {
		return nil, "", 0, err
	}
	return calls, next, pending, nil
}

func (s *Service) countInto(ctx context.Context, tenant string, n *int) error {
	if err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM tool_calls WHERE tenant_id = $1 AND status = 'pending' AND expires_at > now()`,
		tenant).Scan(n); err != nil {
		return fmt.Errorf("count held calls: %w", err)
	}
	return nil
}

// Count is the inbox at a glance: how many calls wait, the newest, and when
// the next one expires. Cheap enough to poll every few seconds.
type Count struct {
	Pending           int        `json:"pending_count"`
	NewestCallID      *string    `json:"newest_call_id"`
	NewestRequestedAt *time.Time `json:"newest_requested_at"`
	NextExpiresAt     *time.Time `json:"next_expires_at"`
}

func (s *Service) Count(ctx context.Context, tenant string) (Count, error) {
	if tenant == "" {
		return Count{}, store.ErrNoTenant
	}
	var c Count
	err := s.pool.QueryRow(ctx, `
		SELECT count(*), max(created_at), min(expires_at),
			(SELECT id::text FROM tool_calls n WHERE n.tenant_id = $1 AND n.status = 'pending' AND n.expires_at > now()
			 ORDER BY n.seq DESC LIMIT 1)
		FROM tool_calls WHERE tenant_id = $1 AND status = 'pending' AND expires_at > now()`,
		tenant).Scan(&c.Pending, &c.NewestRequestedAt, &c.NextExpiresAt, &c.NewestCallID)
	if err != nil {
		return Count{}, fmt.Errorf("count held calls: %w", err)
	}
	return c, nil
}

// Get reads one held call of the tenant.
func (s *Service) Get(ctx context.Context, tenant, id string) (Call, error) {
	if tenant == "" {
		return Call{}, store.ErrNoTenant
	}
	if !ValidID(id) {
		return Call{}, ErrNotFound
	}
	return s.get(ctx, s.pool, tenant, id)
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s *Service) get(ctx context.Context, q querier, tenant, id string) (Call, error) {
	c, err := s.scanCall(q.QueryRow(ctx, `SELECT `+callColumns+callFrom+` WHERE c.id = $1::uuid AND c.tenant_id = $2`, id, tenant))
	if errors.Is(err, pgx.ErrNoRows) {
		return Call{}, ErrNotFound
	}
	return c, err
}

// Decide approves or rejects a pending call, exactly once. On approve the
// stored call runs before Decide returns, and the returned Call carries its
// result. A call that is no longer pending comes back with ErrDecided and its
// current state.
func (s *Service) Decide(ctx context.Context, tenant, id string, approve bool, by Decider, reason string) (Call, error) {
	if tenant == "" {
		return Call{}, store.ErrNoTenant
	}
	if !ValidID(id) {
		return Call{}, ErrNotFound
	}
	current, err := s.get(ctx, s.pool, tenant, id)
	if err != nil {
		return Call{}, err
	}
	if current.Status != StatusPending {
		return current, ErrDecided
	}
	if approve {
		if s.CheckAvailable != nil {
			online, err := s.CheckAvailable(ctx, tenant, current.AgentID, current.Tool)
			if err != nil {
				return current, err
			}
			if !online {
				return current, ErrRunnerOffline
			}
		}
		// Approving runs the tool as the agent. If the agent has since lost
		// the grant (or the tool is gone), refuse; the person can reject.
		// This is the quick answer; the check that holds is repeated, with
		// locks, inside the decision's transaction below.
		if _, ok, err := s.catalog.Lookup(ctx, tenant, current.Tool); err != nil {
			return Call{}, fmt.Errorf("tool lookup: %w", err)
		} else if !ok {
			return current, ErrUnavailable
		}
		granted, err := s.grants.HasGrant(ctx, tenant, current.AgentID, current.Tool)
		if err != nil {
			return Call{}, fmt.Errorf("grant check: %w", err)
		}
		if !granted {
			return current, ErrUnavailable
		}
		if err := s.checkSelfApproval(ctx, current, by); err != nil {
			return current, err
		}
	}

	status, code := StatusRejected, pipeline.Rejected
	if approve {
		status, code = StatusApproved, pipeline.Approved
	}
	// The decision, its audit row and its notifications commit together.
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
		var spec string
		err := tx.QueryRow(ctx, `
			SELECT COALESCE(`+store.ToolLiveHashSQL+`, '') FROM grants g`+store.ToolJoin+`
				JOIN agents a ON a.id = g.agent_id
			WHERE g.tenant_id = $1 AND g.agent_id = $2::uuid AND g.tool_name = $3
				AND`+store.ToolUsable+`AND a.revoked_at IS NULL
			FOR SHARE OF g, t, a`, tenant, current.AgentID, current.Tool).Scan(&spec)
		if errors.Is(err, pgx.ErrNoRows) {
			return current, ErrUnavailable
		}
		if err != nil {
			return Call{}, fmt.Errorf("grant check: %w", err)
		}
		if spec != current.specHash {
			return current, ErrToolChanged
		}
	}
	var won bool
	err = tx.QueryRow(ctx, `
		UPDATE tool_calls SET status = $3, decided_by = $4, decided_by_name = $5, decided_by_email = $6,
			decided_at = now(), reason = $7
		WHERE id = $1::uuid AND tenant_id = $2 AND status = 'pending' AND expires_at > now()
		RETURNING true`, id, tenant, status, by.ID, nullable(clip(by.Name, 200)), nullable(clip(by.Email, 200)),
		nullable(reason)).Scan(&won)
	if errors.Is(err, pgx.ErrNoRows) {
		// Someone else decided first, or it expired a moment ago.
		_ = tx.Rollback(ctx)
		now, err := s.get(ctx, s.pool, tenant, id)
		if err != nil {
			return Call{}, err
		}
		return now, ErrDecided
	}
	if err != nil {
		return Call{}, fmt.Errorf("decide: %w", err)
	}
	decisionReason := status + " by " + by.Label()
	if by.ViaSlack {
		decisionReason += " via Slack"
	}
	if reason != "" {
		decisionReason += ": " + reason
	}
	ev := s.event(current, string(code), "approval", decisionReason, by.ID, by.Label())
	ev.StageUS = map[string]int64{"approval": time.Since(start).Microseconds()}
	ev.TotalUS = ev.StageUS["approval"]
	if _, err := audit.WriteWith(ctx, tx, ev); err != nil {
		return Call{}, err
	}
	decided, err := s.get(ctx, tx, tenant, id)
	if err != nil {
		return Call{}, err
	}
	if err := s.announce(ctx, tx, notify.EventDecided, decided); err != nil {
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
			c, _ := s.get(ctx, s.pool, tenant, id)
			return c, fmt.Errorf("record execution: %w", err)
		}
	}
	return s.get(ctx, s.pool, tenant, id)
}

// checkSelfApproval refuses an approval by the agent's creator when the
// tool's policy requires a second person, unless the workspace allows
// self-approval (workspace_settings.allow_self_approval).
func (s *Service) checkSelfApproval(ctx context.Context, c Call, by Decider) error {
	if s.policies == nil || c.AgentCreatedBy == nil || *c.AgentCreatedBy != by.person() {
		return nil
	}
	need, err := s.policies.RequireDistinct(ctx, c.tenant, c.Tool, c.AgentID)
	if err != nil || !need {
		return err
	}
	var allowSelf bool
	err = s.pool.QueryRow(ctx, `SELECT allow_self_approval FROM workspace_settings WHERE tenant_id = $1`, c.tenant).Scan(&allowSelf)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("workspace settings: %w", err)
	}
	if allowSelf {
		return nil
	}
	return ErrSelfApproval
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// errRunTaken: the call was no longer approved-and-unstarted when its run
// was due (the sweeper settled it first).
var errRunTaken = errors.New("approved call was settled before it could run")

// execute runs the stored call once and records the outcome once. It is only
// reached by the one Decide that moved the row to approved. The call is
// marked executing, in the same transaction as the last grant check, before
// the tool starts; a crash after that leaves it executing, and the sweeper
// settles it as execution_unknown. It is never run again automatically (at
// most once, ADR-006).
func (s *Service) execute(ctx context.Context, c Call, by Decider) error {
	start := time.Now()
	stop, groups, err := s.startRun(ctx, c)
	if err != nil {
		return err
	} else if stop != nil {
		return s.recordStopped(ctx, c, by, *stop, time.Since(start).Microseconds())
	}
	if s.duringExecute != nil {
		s.duringExecute()
	}
	var (
		result  json.RawMessage
		errCode *string
		runErr  error
		coded   tools.CodedError
		code    = pipeline.Allowed
		reason  = "executed after approval by " + by.Label()
	)
	entry, ok, lookupErr := s.catalog.Lookup(ctx, c.tenant, c.Tool)
	if lookupErr != nil {
		s.log.Error("tool lookup for an approved call", "error", lookupErr, "call_id", c.ID)
	}
	if lookupErr != nil || !ok {
		e := codeUnavailable
		errCode, runErr, code, reason = &e, errors.New("tool no longer available"), pipeline.Error, "tool unavailable at execution"
	} else {
		runCtx, cancel := context.WithTimeout(tools.WithCaller(ctx, c.AgentID), executeTimeout)
		out, err, crashed := runGuarded(runCtx, entry, retrieval.Scope{Tenant: c.tenant, Groups: groups}, c)
		cancel()
		switch {
		case crashed:
			// The tool may have acted before it crashed: say so, don't guess.
			return s.settleUnknown(ctx, c, "the tool crashed while it ran (approved by "+by.Label()+")", err)
		case errors.Is(err, tools.ErrNotFound):
			e := codeNotFound
			errCode, runErr, reason = &e, err, "executed after approval by "+by.Label()+": not found"
		case errors.As(err, &coded) && coded.MayHaveRun():
			return s.settleUnknown(ctx, c, coded.ToolCode()+" while the tool ran (approved by "+by.Label()+")", err)
		case errors.As(err, &coded):
			e := coded.ToolCode()
			errCode, runErr, code, reason = &e, err, pipeline.Error, "could not run after approval: "+e
		case err != nil:
			e := codeInternal
			errCode, runErr, code, reason = &e, err, pipeline.Error, "tool failed after approval"
		default:
			result = capResult(out)
			if r, ok := out.(*tools.MCPResult); ok && r.IsError {
				e := codeToolError
				errCode, runErr = &e, errors.New(tools.UpstreamToolError)
			}
		}
	}
	us := time.Since(start).Microseconds()

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `
		UPDATE tool_calls SET status = 'approved', executed_at = now(), result = $3, error = $4
		WHERE id = $1::uuid AND tenant_id = $2 AND status = 'executing' AND executed_at IS NULL`,
		c.ID, c.tenant, result, errCode)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("execution already recorded, or settled as unknown")
	}
	ev := s.event(c, string(code), "execute", reason, by.ID, by.Label())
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

// runGuarded runs the tool and turns a panic into crashed=true.
func runGuarded(ctx context.Context, entry *tools.Entry, scope retrieval.Scope, c Call) (out any, err error, crashed bool) {
	defer func() {
		if r := recover(); r != nil {
			out, err, crashed = nil, fmt.Errorf("tool panicked: %v", r), true
		}
	}()
	out, err = entry.Run(ctx, scope, c.Args)
	return out, err, false
}

// stopped is why an approved call may no longer run: the code the agent sees
// and the audit log's reason.
type stopped struct{ code, why string }

// startRun checks, right before the approved call runs, that the agent is
// still active and still holds an enabled grant for the tool, and if so marks
// the call executing in the same transaction. It returns why not (nil when it
// may run).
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
func (s *Service) startRun(ctx context.Context, c Call) (*stopped, []string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// The agent's groups, read under the same lock: the approved call sees
	// exactly the documents the agent itself could see at stage 2.
	var groups []string
	var spec string
	err = tx.QueryRow(ctx, `
		SELECT coalesce(a.groups, '{}'), COALESCE(`+store.ToolLiveHashSQL+`, '') FROM grants g`+store.ToolJoin+`
			JOIN agents a ON a.id = g.agent_id
		WHERE g.tenant_id = $1 AND g.agent_id = $2::uuid AND g.tool_name = $3
			AND`+store.ToolUsable+`AND a.revoked_at IS NULL
		FOR SHARE OF g, t, a`, c.tenant, c.AgentID, c.Tool).Scan(&groups, &spec)
	if err == nil {
		if spec != c.specHash {
			return &stopped{CodeToolChanged, "tool definition changed before execution"}, nil, nil
		}
		tag, err := tx.Exec(ctx, `
			UPDATE tool_calls SET status = 'executing', execution_started_at = now()
			WHERE id = $1::uuid AND tenant_id = $2 AND status = 'approved' AND executed_at IS NULL`, c.ID, c.tenant)
		if err != nil {
			return nil, nil, fmt.Errorf("mark executing: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return nil, nil, errRunTaken
		}
		return nil, groups, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, fmt.Errorf("execution grant check: %w", err)
	}
	// Which one went, for the audit reason. Read without locks: the answer
	// is already "do not run".
	var revoked, granted, enabled bool
	err = tx.QueryRow(ctx, `
		SELECT
			NOT EXISTS (SELECT 1 FROM agents WHERE id = $2::uuid AND tenant_id = $1 AND revoked_at IS NULL),
			EXISTS (SELECT 1 FROM grants WHERE tenant_id = $1 AND agent_id = $2::uuid AND tool_name = $3),
			EXISTS (SELECT 1 FROM tools t WHERE t.name = $3 AND (t.tenant_id IS NULL OR t.tenant_id = $1) AND`+store.ToolUsable+`)`,
		c.tenant, c.AgentID, c.Tool).Scan(&revoked, &granted, &enabled)
	switch {
	case err != nil:
		return nil, nil, fmt.Errorf("execution grant check: %w", err)
	case revoked:
		return &stopped{codeRevoked, "agent revoked before execution"}, nil, nil
	case !granted:
		return &stopped{codeRevoked, "grant removed before execution"}, nil, nil
	case !enabled:
		return &stopped{codeRevoked, "tool disabled before execution"}, nil, nil
	default:
		// Back between the two reads (a re-grant): still refuse. The person
		// approved under the old grant, and the call was stopped once.
		return &stopped{codeRevoked, "grant changed before execution"}, nil, nil
	}
}

// recordStopped settles an approved call that may no longer run: executed_at
// is set (the execution step is over, so pollers stop) with the error code and
// no result, and the execution audit row is DENIED at stage execute, the same
// code stage 3 gives a call without a grant. The person's APPROVED row stays
// as it is; this row says why nothing ran.
func (s *Service) recordStopped(ctx context.Context, c Call, by Decider, stop stopped, us int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	code := stop.code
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
	ev := s.event(c, string(pipeline.Denied), "execute", stop.why+" (approved by "+by.Label()+"; did not run)", by.ID, by.Label())
	ev.Error = &code
	ev.StageUS = map[string]int64{"execute": us}
	ev.TotalUS = us
	if _, err := audit.WriteWith(ctx, tx, ev); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// event is an audit row about call c. actorName is "" for rows no person
// wrote (expiry, the sweeper).
func (s *Service) event(c Call, decision, stage, reason, actor, actorName string) audit.Event {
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
		TraceURL: c.TraceURL,
		Caller:   c.Caller,
		CallID:   &callID,
		StageUS:  map[string]int64{},
	}
	if actor != "" {
		e.Actor = &actor
	}
	if actorName != "" && actorName != actor {
		e.ActorName = &actorName
	}
	return e
}

// announce enqueues event's notifications for c in tx (no notifier: none).
func (s *Service) announce(ctx context.Context, tx pgx.Tx, event string, c Call) error {
	if s.notifier == nil {
		return nil
	}
	return s.notifier.Enqueue(ctx, tx, event, c.notification())
}

func (c Call) notification() notify.Call {
	n := notify.Call{
		ID: c.ID, Tenant: c.tenant, AgentID: c.AgentID, Tool: c.Tool, Status: c.Status,
		Args: audit.Redact(c.Args), RequestedAt: c.RequestedAt, ExpiresAt: c.ExpiresAt, DecidedAt: c.DecidedAt,
		Caller: c.Caller, Executed: c.ExecutedAt != nil,
	}
	if c.Status == StatusPending {
		n.SlackHash = notify.ApprovalArgsHash(c.Args, n.Args)
	}
	if c.AgentName != nil {
		n.AgentName = *c.AgentName
	}
	if c.TraceID != nil {
		n.TraceID = *c.TraceID
	}
	if c.TraceURL != nil {
		n.TraceURL = *c.TraceURL
	}
	if c.Reason != nil {
		n.Reason = *c.Reason
	}
	switch {
	case c.DecidedByName != nil:
		n.DecidedBy = *c.DecidedByName
	case c.DecidedByEmail != nil:
		n.DecidedBy = *c.DecidedByEmail
	case c.DecidedBy != nil:
		n.DecidedBy = *c.DecidedBy
	}
	if c.Error != nil {
		n.Error = *c.Error
	}
	return n
}

func capResult(v any) json.RawMessage {
	if r, ok := v.(*tools.MCPResult); ok {
		v = r.Fit(maxResultBytes)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`{"_unencodable":true}`)
	}
	if len(b) > maxResultBytes {
		b, _ = json.Marshal(map[string]any{"_truncated": true, "_bytes": len(b)})
	}
	return b
}
