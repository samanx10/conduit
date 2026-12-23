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

// Quota caps what one tenant may store. A zero field means no cap.
type Quota struct {
	MaxDocuments int   // TENANT_MAX_DOCUMENTS
	MaxBytes     int64 // TENANT_MAX_BYTES
}

// ErrQuota means the upload would take the tenant past its quota. The reason
// is safe to show the user.
type ErrQuota struct{ Reason string }

func (e ErrQuota) Error() string { return e.Reason }

// EnqueueDocument writes the document row and its ingest job in one
// transaction, so there is never a document without a job (stuck pending
// forever) or a job without a document. The tenant row is created on first
// upload: the web app names workspaces, the gateway owns the rows.
//
// The quota is checked in the same transaction, under a lock on the tenant's
// row: two concurrent uploads for one tenant take turns, so they can't both
// see room for one more file. The usage is summed from documents rather than
// kept in a counter, so it can't drift, and a deleted document frees its
// share as soon as the delete commits.
func (s *Store) EnqueueDocument(ctx context.Context, tenant, title, sourceURI, mime string, size int64, quota Quota) (Queued, error) {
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
	if _, err := tx.Exec(ctx, `SELECT 1 FROM tenants WHERE id = $1 FOR UPDATE`, tenant); err != nil {
		return Queued{}, fmt.Errorf("enqueue lock tenant: %w", err)
	}
	var count int
	var used int64
	if err := tx.QueryRow(ctx,
		`SELECT count(*), coalesce(sum(size_bytes), 0)::bigint FROM documents WHERE tenant_id = $1`,
		tenant).Scan(&count, &used); err != nil {
		return Queued{}, fmt.Errorf("enqueue usage: %w", err)
	}
	if err := quota.check(count, used, size); err != nil {
		return Queued{}, err
	}

	q := Queued{Title: title, Status: "pending", JobStatus: "queued"}
	if err := tx.QueryRow(ctx, `
		INSERT INTO documents (tenant_id, title, source_uri, mime, status, size_bytes)
		VALUES ($1, $2, $3, $4, 'pending', $5)
		RETURNING id`, tenant, title, sourceURI, mime, size).Scan(&q.DocumentID); err != nil {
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

func (q Quota) check(count int, used, size int64) error {
	if q.MaxDocuments > 0 && count+1 > q.MaxDocuments {
		return ErrQuota{fmt.Sprintf(
			"This workspace has reached its limit of %d documents. Delete documents to upload more.", q.MaxDocuments)}
	}
	if q.MaxBytes > 0 && used+size > q.MaxBytes {
		return ErrQuota{fmt.Sprintf(
			"This file would take the workspace past its %s storage limit (%s used). Delete documents to free space.",
			humanBytes(q.MaxBytes), humanBytes(used))}
	}
	return nil
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}
