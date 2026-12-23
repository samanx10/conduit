package audit

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
)

// The "Admin changes" view: admin_events (written by adminlog.Record in the
// same transaction as each change), filtered and paged like the tool-call log.

// AdminFilter narrows the admin change log. Action is exact ("grant.add") or,
// ending in a dot, a prefix ("agent." is every agent change).
type AdminFilter struct {
	Action     string
	TargetType string
	TargetID   string
	Actor      string
	Since      *time.Time
	Until      *time.Time
	Cursor     int64
	Limit      int
}

// ListAdmin reads a tenant's admin changes, newest first, keyset-paginated by id.
func ListAdmin(ctx context.Context, q adminlog.Querier, tenant string, f AdminFilter) ([]adminlog.Stored, string, error) {
	if tenant == "" {
		return nil, "", errors.New("admin events: no tenant")
	}
	limit := f.Limit
	if limit <= 0 || limit > MaxListLimit {
		limit = 50
	}
	where := []string{"tenant_id = $1"}
	args := []any{tenant}
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args))))
	}
	switch {
	case f.Action == "":
	case strings.HasSuffix(f.Action, "."):
		add("starts_with(action, ?)", f.Action)
	default:
		add("action = ?", f.Action)
	}
	if f.TargetType != "" {
		add("target_type = ?", f.TargetType)
	}
	if f.TargetID != "" {
		add("target_id = ?", f.TargetID)
	}
	if f.Actor != "" {
		add("actor = ?", f.Actor)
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
	rows, err := q.Query(ctx, `
		SELECT id, actor, actor_name, action, target_type, target_id, detail, created_at
		FROM admin_events WHERE `+strings.Join(where, " AND ")+` ORDER BY id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, "", fmt.Errorf("admin events: %w", err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (adminlog.Stored, error) {
		var e adminlog.Stored
		err := row.Scan(&e.ID, &e.Actor, &e.ActorName, &e.Action, &e.TargetType, &e.TargetID, &e.Detail, &e.CreatedAt)
		return e, err
	})
	if err != nil {
		return nil, "", fmt.Errorf("admin events: %w", err)
	}
	for i := range events {
		redactDocumentTitle(&events[i])
	}
	next := ""
	if len(events) > limit {
		events = events[:limit]
		next = strconv.FormatInt(events[len(events)-1].ID, 10)
	}
	return events, next, nil
}

// redactDocumentTitle drops the title that document.* events recorded before
// Phase 8's review: every member and the demo sign-in read this log, and a
// restricted document's title is as private as the document (the deletion
// trace keeps it behind the document's groups).
func redactDocumentTitle(e *adminlog.Stored) {
	if e.TargetType == adminlog.TargetDocument {
		delete(e.Detail, "title")
	}
}

// Retention (CBE-18, CPR-14). A workspace may keep its tool-call audit log
// for a set number of days; unset (the default) keeps everything. The
// gateway only records the setting: deleting is `migrate prune-audit`, run
// as the schema owner, because the gateway's role can't delete audit rows.

// RetentionSet is the admin event for a changed retention setting.
const RetentionSet = adminlog.AuditRetentionSet

// Retention bounds, as in the table's CHECK.
const (
	MinRetentionDays = 7
	MaxRetentionDays = 3650
)

var ErrBadRetention = fmt.Errorf("retention must be between %d and %d days, or unset", MinRetentionDays, MaxRetentionDays)

// Prune is one run of migrate prune-audit for a workspace.
type Prune struct {
	ID            int64      `json:"id"`
	RetentionDays int        `json:"retention_days"`
	Cutoff        time.Time  `json:"cutoff"`
	DeletedEvents int64      `json:"deleted_events"`
	RunBy         string     `json:"run_by"`
	StartedAt     time.Time  `json:"started_at"`
	FinishedAt    *time.Time `json:"finished_at"`
}

// RetentionInfo is the setting and the latest prune.
type RetentionInfo struct {
	Days      *int   `json:"retention_days"`
	LastPrune *Prune `json:"last_prune"`
	// OldestEvent is when the oldest audit row still kept was written.
	OldestEvent *time.Time `json:"oldest_event"`
}

func GetRetention(ctx context.Context, pool *pgxpool.Pool, tenant string) (RetentionInfo, error) {
	var info RetentionInfo
	err := pool.QueryRow(ctx, `SELECT audit_retention_days FROM workspace_settings WHERE tenant_id = $1`, tenant).Scan(&info.Days)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return info, fmt.Errorf("retention: %w", err)
	}
	var p Prune
	err = pool.QueryRow(ctx, `
		SELECT id, retention_days, cutoff, deleted_events, run_by, started_at, finished_at
		FROM audit_prunes WHERE tenant_id = $1 ORDER BY id DESC LIMIT 1`, tenant).
		Scan(&p.ID, &p.RetentionDays, &p.Cutoff, &p.DeletedEvents, &p.RunBy, &p.StartedAt, &p.FinishedAt)
	switch {
	case err == nil:
		info.LastPrune = &p
	case !errors.Is(err, pgx.ErrNoRows):
		return info, fmt.Errorf("retention: last prune: %w", err)
	}
	err = pool.QueryRow(ctx, `SELECT created_at FROM audit_events WHERE tenant_id = $1 ORDER BY id LIMIT 1`, tenant).
		Scan(&info.OldestEvent)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return info, fmt.Errorf("retention: oldest event: %w", err)
	}
	return info, nil
}

// SetRetention sets (days) or clears (nil) the tenant's retention, logged as
// audit_retention.set in the same transaction.
func SetRetention(ctx context.Context, pool *pgxpool.Pool, tenant string, days *int, by adminlog.Actor) error {
	if days != nil && (*days < MinRetentionDays || *days > MaxRetentionDays) {
		return ErrBadRetention
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, $1) ON CONFLICT (id) DO NOTHING`, tenant); err != nil {
		return err
	}
	var before *int
	err = tx.QueryRow(ctx, `SELECT audit_retention_days FROM workspace_settings WHERE tenant_id = $1`, tenant).Scan(&before)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if (before == nil && days == nil) || (before != nil && days != nil && *before == *days) {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO workspace_settings (tenant_id, audit_retention_days, updated_by) VALUES ($1, $2, $3)
		ON CONFLICT (tenant_id) DO UPDATE SET audit_retention_days = EXCLUDED.audit_retention_days,
			updated_by = EXCLUDED.updated_by, updated_at = now()`, tenant, days, by.ID); err != nil {
		return fmt.Errorf("set retention: %w", err)
	}
	detail := map[string]any{"retention_days": nil, "before": nil}
	if days != nil {
		detail["retention_days"] = *days
	}
	if before != nil {
		detail["before"] = *before
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, RetentionSet, adminlog.TargetWorkspace, tenant, detail)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// PruneResult is what one tenant's prune removed.
type PruneResult struct {
	Tenant  string
	Days    int
	Cutoff  time.Time
	Deleted int64
}

// pruneBatch is how many audit rows one prune transaction deletes.
const pruneBatch = 5000

// PruneAll deletes, for every workspace with a retention setting, the audit
// rows older than its retention, in batches, and records each run in
// audit_prunes. It must run as the schema owner (migrate prune-audit): the
// gateway's role has no DELETE on audit_events, and the append-only trigger
// lets a delete through only inside a transaction that names the tenant and
// cutoff. The refusal and poll summaries of deleted rows go with them.
func PruneAll(ctx context.Context, pool *pgxpool.Pool, now time.Time) ([]PruneResult, error) {
	rows, err := pool.Query(ctx, `SELECT tenant_id, audit_retention_days FROM workspace_settings
		WHERE audit_retention_days IS NOT NULL ORDER BY tenant_id`)
	if err != nil {
		return nil, fmt.Errorf("prune: %w", err)
	}
	type policy struct {
		tenant string
		days   int
	}
	todo, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (policy, error) {
		var p policy
		return p, r.Scan(&p.tenant, &p.days)
	})
	if err != nil {
		return nil, fmt.Errorf("prune: %w", err)
	}
	var out []PruneResult
	for _, p := range todo {
		res, err := PruneTenant(ctx, pool, p.tenant, p.days, now)
		if err != nil {
			return out, err
		}
		out = append(out, res)
	}
	return out, nil
}

// PruneTenant deletes one tenant's audit rows older than days before now.
func PruneTenant(ctx context.Context, pool *pgxpool.Pool, tenant string, days int, now time.Time) (PruneResult, error) {
	res := PruneResult{Tenant: tenant, Days: days, Cutoff: now.Add(-time.Duration(days) * 24 * time.Hour).UTC()}
	var runID int64
	if err := pool.QueryRow(ctx, `INSERT INTO audit_prunes (tenant_id, retention_days, cutoff) VALUES ($1, $2, $3)
		RETURNING id`, tenant, days, res.Cutoff).Scan(&runID); err != nil {
		return res, fmt.Errorf("prune %s: %w", tenant, err)
	}
	for {
		n, err := pruneBatchTx(ctx, pool, tenant, res.Cutoff)
		if err != nil {
			return res, fmt.Errorf("prune %s: %w", tenant, err)
		}
		res.Deleted += n
		if _, err := pool.Exec(ctx, `UPDATE audit_prunes SET deleted_events = $2 WHERE id = $1`, runID, res.Deleted); err != nil {
			return res, err
		}
		if n < pruneBatch {
			break
		}
	}
	_, err := pool.Exec(ctx, `UPDATE audit_prunes SET finished_at = now() WHERE id = $1`, runID)
	return res, err
}

func pruneBatchTx(ctx context.Context, pool *pgxpool.Pool, tenant string, cutoff time.Time) (int64, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('conduit.audit_prune_tenant', $1, true),
		set_config('conduit.audit_prune_before', $2, true)`, tenant, cutoff.Format(time.RFC3339Nano)); err != nil {
		return 0, err
	}
	var n int64
	err = tx.QueryRow(ctx, `
		WITH d AS (
			DELETE FROM audit_events WHERE id IN (
				SELECT id FROM audit_events WHERE tenant_id = $1 AND created_at < $2 ORDER BY id LIMIT `+strconv.Itoa(pruneBatch)+`)
			RETURNING id
		), r AS (
			DELETE FROM audit_refusal_counts WHERE tenant_id = $1 AND first_audit_id IN (SELECT id FROM d)
		), p AS (
			DELETE FROM audit_poll_counts WHERE tenant_id = $1 AND first_audit_id IN (SELECT id FROM d)
		)
		SELECT count(*) FROM d`, tenant, cutoff).Scan(&n)
	if err != nil {
		return 0, err
	}
	return n, tx.Commit(ctx)
}
