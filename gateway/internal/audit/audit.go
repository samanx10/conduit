// Package audit writes and reads the append-only log of tool calls: one row
// per call, whatever the decision, with per-stage latency.
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Event struct {
	ID       int64            `json:"id"`
	TenantID string           `json:"tenant_id"`
	AgentID  string           `json:"agent_id"`
	Tool     string           `json:"tool"`
	Args     json.RawMessage  `json:"args"`
	Decision string           `json:"decision"`
	Stage    string           `json:"stage"`
	Reason   *string          `json:"reason"`
	Error    *string          `json:"error"`
	TraceID  *string          `json:"trace_id"`
	StageUS  map[string]int64 `json:"stage_us"`
	TotalUS  int64            `json:"total_us"`
	Created  time.Time        `json:"created_at"`
}

type Log struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Log { return &Log{pool: pool} }

// Write appends one event and returns its id.
func (l *Log) Write(ctx context.Context, e Event) (int64, error) {
	stages, err := json.Marshal(e.StageUS)
	if err != nil {
		return 0, err
	}
	var args any
	if len(e.Args) > 0 {
		args = e.Args
	}
	var id int64
	err = l.pool.QueryRow(ctx, `
		INSERT INTO audit_events (tenant_id, agent_id, tool_name, args, decision, stage, reason, error, trace_id, stage_us, total_us)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		RETURNING id`,
		e.TenantID, e.AgentID, e.Tool, args, e.Decision, e.Stage, e.Reason, e.Error, e.TraceID, stages, e.TotalUS,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("audit write: %w", err)
	}
	return id, nil
}

type Filter struct {
	AgentID  string
	Tool     string
	Decision string
	TraceID  string
	Since    *time.Time
	Until    *time.Time
	// Cursor is the id of the last row of the previous page; rows come newest first.
	Cursor int64
	Limit  int
}

// List reads one tenant's events, newest first, keyset-paginated by id.
func (l *Log) List(ctx context.Context, tenant string, f Filter) ([]Event, string, error) {
	if tenant == "" {
		return nil, "", fmt.Errorf("audit list: no tenant")
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	where := []string{"tenant_id = $1"}
	args := []any{tenant}
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args))))
	}
	if f.AgentID != "" {
		add("agent_id::text = ?", f.AgentID)
	}
	if f.Tool != "" {
		add("tool_name = ?", f.Tool)
	}
	if f.Decision != "" {
		add("decision = ?", f.Decision)
	}
	if f.TraceID != "" {
		add("trace_id = ?", f.TraceID)
	}
	if f.Since != nil {
		add("created_at >= ?", *f.Since)
	}
	if f.Until != nil {
		add("created_at < ?", *f.Until)
	}
	if f.Cursor > 0 {
		add("id < ?", f.Cursor)
	}
	args = append(args, limit+1)
	query := `SELECT id, tenant_id, agent_id, tool_name, args, decision, stage, reason, error, trace_id, stage_us, total_us, created_at
		FROM audit_events WHERE ` + strings.Join(where, " AND ") + ` ORDER BY id DESC LIMIT $` + strconv.Itoa(len(args))

	rows, err := l.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, "", fmt.Errorf("audit list: %w", err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Event, error) {
		var e Event
		var args, stages []byte
		err := row.Scan(&e.ID, &e.TenantID, &e.AgentID, &e.Tool, &args, &e.Decision, &e.Stage, &e.Reason, &e.Error,
			&e.TraceID, &stages, &e.TotalUS, &e.Created)
		if err != nil {
			return e, err
		}
		if len(args) > 0 {
			e.Args = args
		}
		_ = json.Unmarshal(stages, &e.StageUS)
		return e, nil
	})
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

// maxArgsBytes caps what one audit row stores of a call's arguments.
const maxArgsBytes = 2048

var secretKeys = []string{"password", "secret", "token", "authorization", "api_key", "apikey", "credential"}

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
			lower := strings.ToLower(k)
			masked := false
			for _, s := range secretKeys {
				if strings.Contains(lower, s) {
					t[k] = "[redacted]"
					masked = true
					break
				}
			}
			if !masked {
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
