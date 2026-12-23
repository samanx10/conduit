package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
)

// The sample corpus (assumption A9, audit CUX-01). Loading it is one
// sample_load ingest job per tenant: the worker, which has the corpus on
// disk, expands it into ordinary document and ingest-job rows, so the sample
// goes through the same extract, chunk and embed path as an upload. The
// gateway only queues the job and reports progress; no corpus ships with it.

// SampleLoad is a tenant's sample-corpus load and how far it has got.
type SampleLoad struct {
	// Status is none (never asked for), queued, running, done or failed.
	Status      string     `json:"status"`
	JobID       *int64     `json:"job_id"`
	Error       *string    `json:"error"`
	RequestedAt *time.Time `json:"requested_at"`
	// Expected is how many documents the load queued, once the worker has
	// expanded it (some may have been skipped as already present).
	Expected *int `json:"expected"`
	// Documents counts the sample documents now in the workspace that the
	// caller can see, by document status.
	Documents map[string]int `json:"documents"`
}

// Finished is true once every sample document has left the queue.
func (l SampleLoad) Finished() bool {
	return l.Status == "done" && l.Documents["pending"] == 0 && l.Documents["ingesting"] == 0
}

// RequestSample queues the sample load for a tenant, once. A second request
// while one is queued, running or done returns that one (created is false);
// after a failed load it queues a new job. teams are the workspace's team
// slugs: sample documents that the corpus restricts to a team keep the
// restriction only when the workspace has that team. Already validated.
func (s *Store) RequestSample(ctx context.Context, tenant string, groups []string, teams []string, by adminlog.Actor) (SampleLoad, bool, error) {
	if tenant == "" {
		return SampleLoad{}, false, fmt.Errorf("sample: no tenant")
	}
	if teams == nil {
		teams = []string{}
	}
	params, err := json.Marshal(map[string]any{"teams": teams})
	if err != nil {
		return SampleLoad{}, false, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SampleLoad{}, false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(ctx,
		`INSERT INTO tenants (id, name) VALUES ($1, $1) ON CONFLICT (id) DO NOTHING`, tenant); err != nil {
		return SampleLoad{}, false, fmt.Errorf("sample tenant: %w", err)
	}
	var id int64
	err = tx.QueryRow(ctx, `
		INSERT INTO ingest_jobs (kind, tenant_id, requested_by, params)
		VALUES ('sample_load', $1, $2, $3)
		ON CONFLICT (tenant_id) WHERE kind = 'sample_load' AND status <> 'failed' DO NOTHING
		RETURNING id`, tenant, nullIfEmpty(by.ID), params).Scan(&id)
	created := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return SampleLoad{}, false, fmt.Errorf("sample job: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return SampleLoad{}, false, err
	}
	load, err := s.SampleStatus(ctx, tenant, groups)
	return load, created, err
}

// SampleStatus reports the tenant's latest sample load and its documents.
func (s *Store) SampleStatus(ctx context.Context, tenant string, groups []string) (SampleLoad, error) {
	if tenant == "" {
		return SampleLoad{}, fmt.Errorf("sample: no tenant")
	}
	if groups == nil {
		groups = []string{}
	}
	load := SampleLoad{Status: "none", Documents: map[string]int{}}
	for _, st := range DocumentStatuses {
		load.Documents[st] = 0
	}
	var (
		id        int64
		status    string
		lastError *string
		created   time.Time
		result    map[string]any
	)
	err := s.pool.QueryRow(ctx, `
		SELECT id, status, last_error, created_at, result FROM ingest_jobs
		WHERE tenant_id = $1 AND kind = 'sample_load'
		ORDER BY id DESC LIMIT 1`, tenant).Scan(&id, &status, &lastError, &created, &result)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return SampleLoad{}, fmt.Errorf("sample status: %w", err)
	default:
		load.Status, load.JobID, load.Error, load.RequestedAt = status, &id, lastError, &created
		if n, ok := result["documents"].(float64); ok {
			v := int(n)
			load.Expected = &v
		}
	}
	rows, err := s.pool.Query(ctx, `
		SELECT d.status, count(*)::int FROM documents d
		WHERE `+visibleDocuments+` AND starts_with(d.source_uri, $3)
		GROUP BY d.status`, tenant, groups, SampleURIPrefix)
	if err != nil {
		return SampleLoad{}, fmt.Errorf("sample documents: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return SampleLoad{}, err
		}
		load.Documents[st] = n
	}
	return load, rows.Err()
}
