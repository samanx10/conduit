// Package audit writes and reads the append-only log of tool calls, with
// per-stage latency. Allowed, held, decided and executed calls get one row
// each. Refusals are summarised: the first refusal per tenant, agent, tool and
// decision in a minute gets a full row, and the later ones in that minute only
// add to that row's suppressed_count (WriteRefusal, migration 00080).
package audit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Event struct {
	ID       int64           `json:"id"`
	TenantID string          `json:"tenant_id"`
	AgentID  string          `json:"agent_id"`
	Tool     string          `json:"tool"`
	Args     json.RawMessage `json:"args"`
	Decision string          `json:"decision"`
	Stage    string          `json:"stage"`
	Reason   *string         `json:"reason"`
	Error    *string         `json:"error"`
	TraceID  *string         `json:"trace_id"`
	// CallID links the rows of one held call (request, decision, execution).
	CallID *string `json:"call_id"`
	// Actor is the person who decided a held call ("agent:<id>" when the
	// agent withdrew it); nil for an agent's own call.
	Actor *string `json:"actor"`
	// ActorName is the actor's display name when the row was written.
	ActorName *string `json:"actor_name"`
	// TraceURL and Caller come from the request's _meta (contract K3): where
	// the calling product shows this run, and who it says is calling.
	TraceURL *string          `json:"trace_url"`
	Caller   json.RawMessage  `json:"caller"`
	StageUS  map[string]int64 `json:"stage_us"`
	TotalUS  int64            `json:"total_us"`
	Created  time.Time        `json:"created_at"`
	// SuppressedCount is how many later refusals of the same kind (tenant,
	// agent, tool, decision, minute) were summarised into this row instead of
	// getting rows of their own. 0 for every row that is not such a summary.
	SuppressedCount int64 `json:"suppressed_count"`
	// Samples are the latest summarised refusals (at most 10, newest first),
	// so a storm can still be joined to the runs that caused it (CPR-20).
	Samples []RefusalSample `json:"samples,omitempty"`
	// RepeatCount is how many later status polls of the same call saw the
	// same state and were counted into this row (XDX-14).
	RepeatCount int64 `json:"repeat_count"`
}

// RefusalSample is one refusal summarised into a row: its trace id, the
// sha256 of its stored (redacted) arguments, a short preview of them, and when.
type RefusalSample struct {
	TraceID    *string   `json:"trace_id"`
	ArgsSHA256 string    `json:"args_sha256"`
	Preview    string    `json:"preview"`
	At         time.Time `json:"at"`
}

// MaxSamples bounds the ring on each summarised refusal row.
const MaxSamples = 10

type Log struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Log { return &Log{pool: pool} }

// Querier is a pool or a transaction: a decision on a held call writes its
// audit row in the same transaction as the decision.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Write appends one event and returns its id.
func (l *Log) Write(ctx context.Context, e Event) (int64, error) {
	return WriteWith(ctx, l.pool, e)
}

// WriteWith appends one event through q.
func WriteWith(ctx context.Context, q Querier, e Event) (int64, error) {
	stages, err := json.Marshal(e.StageUS)
	if err != nil {
		return 0, err
	}
	var args any
	if len(e.Args) > 0 {
		args = e.Args
	}
	var caller any
	if len(e.Caller) > 0 {
		caller = e.Caller
	}
	var id int64
	err = q.QueryRow(ctx, `
		INSERT INTO audit_events (tenant_id, agent_id, tool_name, args, decision, stage, reason, error, trace_id,
			stage_us, total_us, call_id, actor, actor_name, trace_url, caller)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
		RETURNING id`,
		e.TenantID, e.AgentID, e.Tool, args, e.Decision, e.Stage, e.Reason, e.Error, e.TraceID, stages, e.TotalUS,
		e.CallID, e.Actor, e.ActorName, e.TraceURL, caller,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("audit write: %w", err)
	}
	return id, nil
}

// RefusalWindow is the length of one summarising window for refusals.
const RefusalWindow = time.Minute

// UnknownTool is the count key of every tool name the registry doesn't have,
// so a caller inventing names shares one window instead of opening one each.
const UnknownTool = "*"

// WriteRefusal records a refused call (DENIED, INVALID_ARGS, RATE_LIMITED).
// The first refusal per tenant, agent, toolKey and decision in the window that
// contains at gets a full audit row; every later one only adds one to that
// window's count. It returns the id of the window's audit row either way, and
// whether this call wrote it.
//
// One statement, one round trip: the count row is upserted with an audit id
// drawn from audit_events' sequence, and only when that upsert inserted (the
// count is still 0) is the audit row written, with that id. Concurrent first
// refusals queue on the count row's key, so exactly one writes the row. A
// conflicting upsert still draws an id, so audit ids have gaps; nothing reads
// meaning into them.
//
// Each summarised refusal also goes into the row's sample ring: the latest
// MaxSamples, newest first, each with its trace id, the sha256 of its stored
// arguments, a 256-character preview and the time (CPR-20).
func (l *Log) WriteRefusal(ctx context.Context, e Event, toolKey string, at time.Time) (int64, bool, error) {
	stages, err := json.Marshal(e.StageUS)
	if err != nil {
		return 0, false, err
	}
	var args any
	if len(e.Args) > 0 {
		args = e.Args
	}
	sample, err := json.Marshal(sampleOf(e, at))
	if err != nil {
		return 0, false, err
	}
	var id int64
	var first bool
	err = l.pool.QueryRow(ctx, `
		WITH c AS (
			INSERT INTO audit_refusal_counts AS r (tenant_id, agent_id, tool_name, decision, window_start, first_audit_id)
			VALUES ($1::text, $2::uuid, $16::text, $5::text, $17::timestamptz, nextval('audit_events_id_seq'))
			ON CONFLICT (tenant_id, agent_id, tool_name, decision, window_start)
			DO UPDATE SET suppressed_count = r.suppressed_count + 1, last_at = now(),
				samples = jsonb_path_query_array(jsonb_build_array($18::jsonb) || r.samples, '$[0 to `+strconv.Itoa(MaxSamples-1)+`]')
			RETURNING r.first_audit_id, r.suppressed_count = 0 AS first
		), a AS (
			INSERT INTO audit_events (id, tenant_id, agent_id, tool_name, args, decision, stage, reason, error, trace_id,
				stage_us, total_us, call_id, actor, trace_url, caller)
			SELECT c.first_audit_id, $1::text, $2::uuid, $3::text, $4::jsonb, $5::text, $6::text, $7::text, $8::text,
				$9::text, $10::jsonb, $11::bigint, $12::uuid, $13::text, $14::text, $15::jsonb
			FROM c WHERE c.first
		)
		SELECT first_audit_id, first FROM c`,
		e.TenantID, e.AgentID, e.Tool, args, e.Decision, e.Stage, e.Reason, e.Error, e.TraceID, stages, e.TotalUS,
		e.CallID, e.Actor, e.TraceURL, nullJSON(e.Caller), toolKey, at.UTC().Truncate(RefusalWindow), sample,
	).Scan(&id, &first)
	if err != nil {
		return 0, false, fmt.Errorf("audit write refusal: %w", err)
	}
	return id, first, nil
}

func sampleOf(e Event, at time.Time) RefusalSample {
	sum := sha256.Sum256(e.Args)
	return RefusalSample{TraceID: e.TraceID, ArgsSHA256: hex.EncodeToString(sum[:]),
		Preview: truncate(string(e.Args), 256), At: at.UTC()}
}

func nullJSON(v json.RawMessage) any {
	if len(v) == 0 {
		return nil
	}
	return v
}

// WritePoll records a status poll (get_call_status, withdraw_call) of callID
// that saw state. The first poll per tenant, agent, call and state gets a
// full audit row; every later one only counts into that row's repeats. Like
// WriteRefusal: one statement, the count row first, the audit row with an id
// drawn from the same sequence only when the count row is new.
func (l *Log) WritePoll(ctx context.Context, e Event, callID, state string) (int64, bool, error) {
	if !validUUID(callID) {
		id, err := l.Write(ctx, e)
		return id, true, err
	}
	stages, err := json.Marshal(e.StageUS)
	if err != nil {
		return 0, false, err
	}
	if len(state) > 40 {
		state = state[:40]
	}
	var args any
	if len(e.Args) > 0 {
		args = e.Args
	}
	var id int64
	var first bool
	err = l.pool.QueryRow(ctx, `
		WITH c AS (
			INSERT INTO audit_poll_counts AS p (tenant_id, agent_id, call_id, state, first_audit_id)
			VALUES ($1::text, $2::uuid, $16::uuid, $17::text, nextval('audit_events_id_seq'))
			ON CONFLICT (tenant_id, agent_id, call_id, state)
			DO UPDATE SET repeats = p.repeats + 1, last_at = now()
			RETURNING p.first_audit_id, p.repeats = 0 AS first
		), a AS (
			INSERT INTO audit_events (id, tenant_id, agent_id, tool_name, args, decision, stage, reason, error, trace_id,
				stage_us, total_us, call_id, actor, trace_url, caller)
			SELECT c.first_audit_id, $1::text, $2::uuid, $3::text, $4::jsonb, $5::text, $6::text, $7::text, $8::text,
				$9::text, $10::jsonb, $11::bigint, $12::uuid, $13::text, $14::text, $15::jsonb
			FROM c WHERE c.first
		)
		SELECT first_audit_id, first FROM c`,
		e.TenantID, e.AgentID, e.Tool, args, e.Decision, e.Stage, e.Reason, e.Error, e.TraceID, stages, e.TotalUS,
		e.CallID, e.Actor, e.TraceURL, nullJSON(e.Caller), callID, state,
	).Scan(&id, &first)
	if err != nil {
		return 0, false, fmt.Errorf("audit write poll: %w", err)
	}
	return id, first, nil
}

type Filter struct {
	AgentID  string
	Tool     string
	Decision string
	TraceID  string
	CallID   string
	Actor    string
	Since    *time.Time
	Until    *time.Time
	// ExcludeTools drops rows of these tools (the system tools, by default
	// on the audit page).
	ExcludeTools []string
	// Cursor is the id of the last row of the previous page; rows come newest first.
	Cursor int64
	// After keeps only rows newer than this id (the live tail).
	After int64
	Limit int
}

// MaxListLimit is the largest page List returns.
const MaxListLimit = 200

// List reads one tenant's events, newest first, keyset-paginated by id.
func (l *Log) List(ctx context.Context, tenant string, f Filter) ([]Event, string, error) {
	if tenant == "" {
		return nil, "", fmt.Errorf("audit list: no tenant")
	}
	// agent_id and call_id are uuids: anything else matches no row, and is
	// answered as such rather than as a cast error.
	if (f.AgentID != "" && !validUUID(f.AgentID)) || (f.CallID != "" && !validUUID(f.CallID)) {
		return []Event{}, "", nil
	}
	limit := f.Limit
	if limit <= 0 || limit > MaxListLimit {
		limit = 50
	}
	events, err := l.page(ctx, tenant, f, limit+1)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(events) > limit {
		events = events[:limit]
		next = strconv.FormatInt(events[len(events)-1].ID, 10)
	}
	return events, next, nil
}

// whereOf is the WHERE clause and arguments for f.
func whereOf(tenant string, f Filter) (string, []any) {
	where := []string{"e.tenant_id = $1"}
	args := []any{tenant}
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args))))
	}
	if f.AgentID != "" {
		add("e.agent_id = ?::uuid", f.AgentID)
	}
	if f.Tool != "" {
		add("e.tool_name = ?", f.Tool)
	}
	if f.Decision != "" {
		add("e.decision = ?", f.Decision)
	}
	if f.TraceID != "" {
		add("e.trace_id = ?", f.TraceID)
	}
	if f.CallID != "" {
		add("e.call_id = ?::uuid", f.CallID)
	}
	if f.Actor != "" {
		add("e.actor = ?", f.Actor)
	}
	if f.Since != nil {
		add("e.created_at >= ?", *f.Since)
	}
	if f.Until != nil {
		add("e.created_at < ?", *f.Until)
	}
	if len(f.ExcludeTools) > 0 {
		add("NOT (e.tool_name = ANY(?))", f.ExcludeTools)
	}
	if f.Cursor > 0 {
		add("e.id < ?", f.Cursor)
	}
	if f.After > 0 {
		add("e.id > ?", f.After)
	}
	return strings.Join(where, " AND "), args
}

// CountUpTo counts the rows matching f, stopping at n (an export's cap).
func (l *Log) CountUpTo(ctx context.Context, tenant string, f Filter, n int) (int, error) {
	if !ValidFilter(f) {
		return 0, nil
	}
	where, args := whereOf(tenant, f)
	args = append(args, n)
	var c int
	err := l.pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM audit_events e WHERE `+where+
		` LIMIT $`+strconv.Itoa(len(args))+`) x`, args...).Scan(&c)
	return c, err
}

// page reads up to n rows matching f, newest first.
func (l *Log) page(ctx context.Context, tenant string, f Filter, n int) ([]Event, error) {
	whereSQL, args := whereOf(tenant, f)
	args = append(args, n)
	// A row that later refusals or polls were counted into carries the
	// count: one unique-index lookup per row on the page, tenant-checked too.
	query := `SELECT e.id, e.tenant_id, e.agent_id, e.tool_name, e.args, e.decision, e.stage, e.reason, e.error,
			e.trace_id, e.call_id, e.actor, e.actor_name, e.trace_url, e.caller, e.stage_us, e.total_us, e.created_at,
			COALESCE(c.suppressed_count, 0), COALESCE(c.samples, '[]'::jsonb), COALESCE(p.repeats, 0)
		FROM audit_events e
		LEFT JOIN audit_refusal_counts c ON c.first_audit_id = e.id AND c.tenant_id = e.tenant_id
		LEFT JOIN audit_poll_counts p ON p.first_audit_id = e.id AND p.tenant_id = e.tenant_id
		WHERE ` + whereSQL + ` ORDER BY e.id DESC LIMIT $` + strconv.Itoa(len(args))

	rows, err := l.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("audit list: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Event, error) {
		var e Event
		var args, stages, caller, samples []byte
		err := row.Scan(&e.ID, &e.TenantID, &e.AgentID, &e.Tool, &args, &e.Decision, &e.Stage, &e.Reason, &e.Error,
			&e.TraceID, &e.CallID, &e.Actor, &e.ActorName, &e.TraceURL, &caller, &stages, &e.TotalUS, &e.Created,
			&e.SuppressedCount, &samples, &e.RepeatCount)
		if err != nil {
			return e, err
		}
		if len(args) > 0 {
			e.Args = args
		}
		if len(caller) > 0 {
			e.Caller = caller
		}
		_ = json.Unmarshal(stages, &e.StageUS)
		_ = json.Unmarshal(samples, &e.Samples)
		return e, nil
	})
}

// ValidFilter reports whether f's uuid filters can match anything.
func ValidFilter(f Filter) bool {
	return (f.AgentID == "" || validUUID(f.AgentID)) && (f.CallID == "" || validUUID(f.CallID))
}

// exportBatch is how many rows Export reads per query.
const exportBatch = 1000

// Export streams every row matching f, newest first, to each, at most max
// rows (keyset pages of exportBatch, so memory stays flat whatever the size).
// It returns how many rows it sent and whether the cap cut the export short.
func (l *Log) Export(ctx context.Context, tenant string, f Filter, max int, each func(Event) error) (int, bool, error) {
	if tenant == "" {
		return 0, false, fmt.Errorf("audit export: no tenant")
	}
	if !ValidFilter(f) {
		return 0, false, nil
	}
	sent := 0
	for {
		n := exportBatch
		if left := max - sent; left < n {
			n = left
		}
		if n <= 0 {
			// One more row would mean the cap cut it short.
			more, err := l.page(ctx, tenant, f, 1)
			return sent, err == nil && len(more) > 0, err
		}
		events, err := l.page(ctx, tenant, f, n)
		if err != nil {
			return sent, false, err
		}
		for _, e := range events {
			if err := each(e); err != nil {
				return sent, false, err
			}
			sent++
		}
		if len(events) < n {
			return sent, false, nil
		}
		f.Cursor = events[len(events)-1].ID
	}
}

// maxArgsBytes caps what one audit row stores of a call's arguments.
const maxArgsBytes = 2048

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func validUUID(s string) bool { return uuidPattern.MatchString(s) }

// secretFragments mask a key that contains them anywhere ("db_password",
// "X-Session-Id", "privateKey"). secretWords are too short for that ("otp" is
// inside "footprint") and mask a key only when they are a whole word of it
// ("otp", "user_pwd", "smsOTP"). None of them is inside a key the built-in
// tools take (query, limit, chunk_id, email, reason, call_id).
var (
	secretFragments = []string{"passw", "secret", "token", "authorization", "bearer", "api_key", "apikey",
		"credential", "private", "cookie", "session"}
	secretWords = []string{"pwd", "otp"}
)

func secretKey(k string) bool {
	lower := strings.ToLower(k)
	for _, s := range secretFragments {
		if strings.Contains(lower, s) {
			return true
		}
	}
	for _, w := range keyWords(k) {
		for _, s := range secretWords {
			if w == s {
				return true
			}
		}
	}
	return false
}

// keyWords splits a key into lower-case words at separators and at
// lower-to-upper case changes: "smsOTP_code" is sms, otp, code.
func keyWords(k string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, string(cur))
			cur = cur[:0]
		}
	}
	prevLower := false
	for _, r := range k {
		switch {
		case unicode.IsUpper(r):
			if prevLower {
				flush()
			}
			cur = append(cur, unicode.ToLower(r))
			prevLower = false
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			cur = append(cur, r)
			prevLower = true
		default:
			flush()
			prevLower = false
		}
	}
	flush()
	return words
}

// RedactKeep is Redact for arguments that failed validation: only the
// top-level keys in keep are stored, so a mistyped or invented key (which can
// hold anything) never reaches the log. How many were dropped is stored as
// _dropped_keys. Arguments that are not a JSON object are stored as Redact
// stores them.
func RedactKeep(raw json.RawMessage, keep map[string]bool) json.RawMessage {
	var obj map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &obj) != nil || obj == nil {
		return Redact(raw)
	}
	dropped := 0
	for k := range obj {
		if !keep[k] {
			delete(obj, k)
			dropped++
		}
	}
	if dropped > 0 {
		obj["_dropped_keys"] = json.RawMessage(strconv.Itoa(dropped))
	}
	return Redact(mustJSON(obj))
}

// Redact masks secret-looking keys at any depth and caps the size. The full
// arguments were validated and executed; the log keeps what a reviewer needs.
func Redact(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return mustJSON(map[string]any{"_unparsed": truncate(string(raw), 256)})
	}
	v = redactValue(v)
	out := mustJSON(v)
	if len(out) > maxArgsBytes {
		return mustJSON(map[string]any{"_truncated": true, "_bytes": len(out), "preview": truncate(string(out), 512)})
	}
	return out
}

func redactValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, inner := range t {
			if secretKey(k) {
				t[k] = "[redacted]"
			} else {
				t[k] = redactValue(inner)
			}
		}
		return t
	case []any:
		for i := range t {
			t[i] = redactValue(t[i])
		}
		return t
	case string:
		return truncate(t, 512)
	default:
		return v
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`null`)
	}
	return b
}
