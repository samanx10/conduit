package store

import (
	"context"
	"fmt"
)

// Queued is what an upload returns: the new document and its ingest job.
type Queued struct {
	DocumentID string `json:"document_id"`
	JobID      int64  `json:"job_id"`
	Title      string `json:"title"`
	Status     string `json:"status"`
	JobStatus  string `json:"job_status"`
}

// EnqueueDocument writes the document row and its ingest job in one
// transaction, so there is never a document without a job (stuck pending
// forever) or a job without a document. The tenant row is created on first
// upload: the web app names workspaces, the gateway owns the rows.
func (s *Store) EnqueueDocument(ctx context.Context, tenant, title, sourceURI, mime string) (Queued, error) {
	if tenant == "" {
		return Queued{}, fmt.Errorf("enqueue: no tenant")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Queued{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	if _, err := tx.Exec(ctx,
		`INSERT INTO tenants (id, name) VALUES ($1, $1) ON CONFLICT (id) DO NOTHING`, tenant); err != nil {
		return Queued{}, fmt.Errorf("enqueue tenant: %w", err)
	}
	q := Queued{Title: title, Status: "pending", JobStatus: "queued"}
	if err := tx.QueryRow(ctx, `
		INSERT INTO documents (tenant_id, title, source_uri, mime, status)
		VALUES ($1, $2, $3, $4, 'pending')
		RETURNING id`, tenant, title, sourceURI, mime).Scan(&q.DocumentID); err != nil {
		return Queued{}, fmt.Errorf("enqueue document: %w", err)
	}
	if err := tx.QueryRow(ctx,
		`INSERT INTO ingest_jobs (document_id) VALUES ($1) RETURNING id`, q.DocumentID).Scan(&q.JobID); err != nil {
		return Queued{}, fmt.Errorf("enqueue job: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Queued{}, err
	}
	return q, nil
}
