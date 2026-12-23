package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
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

// Upload is one stored file to queue for ingestion.
type Upload struct {
	Tenant    string
	Title     string
	SourceURI string
	Mime      string
	Size      int64
	// SHA256 is the hex SHA-256 of the stored bytes; empty skips the
	// duplicate check (fixtures).
	SHA256 string
	// CreatedBy is the uploader's subject.
	CreatedBy string
	// ACL limits the document to these teams; empty means everyone in the
	// workspace. Already validated with CleanACL.
	ACL []string
}

// ErrDuplicate means the tenant already holds a document with these exact
// bytes. Nothing was queued; the caller deletes what it stored.
type ErrDuplicate struct {
	ID     string   `json:"id"`
	Title  string   `json:"title"`
	Status string   `json:"status"`
	ACL    []string `json:"-"`
}

// VisibleTo says whether a caller with these groups may see the duplicate.
func (e ErrDuplicate) VisibleTo(groups []string) bool {
	return len(e.ACL) == 0 || CheckReachable(e.ACL, groups) == nil
}

func (e ErrDuplicate) Error() string { return "already uploaded as " + e.Title }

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
//
// The duplicate check runs first, under the same lock: the same bytes
// uploaded twice (or by two people at once) give ErrDuplicate naming the
// first document, never a second set of chunks, and never a quota refusal
// for a file the workspace already has. The unique index on
// (tenant_id, content_sha256) is the backstop.
func (s *Store) EnqueueDocument(ctx context.Context, up Upload, quota Quota) (Queued, error) {
	if up.Tenant == "" {
		return Queued{}, fmt.Errorf("enqueue: no tenant")
	}
	tenant := up.Tenant
	acl := up.ACL
	if acl == nil {
		acl = []string{}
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
	if up.SHA256 != "" {
		if dup, err := duplicateOf(ctx, tx, tenant, up.SHA256); err != nil || dup != nil {
			if err != nil {
				return Queued{}, err
			}
			return Queued{}, *dup
		}
	}
	var count int
	var used int64
	if err := tx.QueryRow(ctx,
		`SELECT count(*), coalesce(sum(size_bytes), 0)::bigint FROM documents WHERE tenant_id = $1`,
		tenant).Scan(&count, &used); err != nil {
		return Queued{}, fmt.Errorf("enqueue usage: %w", err)
	}
	if err := quota.check(count, used, up.Size); err != nil {
		return Queued{}, err
	}

	q := Queued{Title: up.Title, Status: "pending", JobStatus: "queued"}
	err = tx.QueryRow(ctx, `
		INSERT INTO documents (tenant_id, title, source_uri, mime, status, size_bytes, content_sha256, created_by, acl)
		VALUES ($1, $2, $3, $4, 'pending', $5, $6, $7, $8)
		RETURNING id`, tenant, up.Title, up.SourceURI, up.Mime, up.Size,
		nullIfEmpty(up.SHA256), nullIfEmpty(up.CreatedBy), acl).Scan(&q.DocumentID)
	if err != nil {
		return Queued{}, fmt.Errorf("enqueue document: %w", err)
	}
	if err := tx.QueryRow(ctx,
		`INSERT INTO ingest_jobs (document_id, requested_by) VALUES ($1, $2) RETURNING id`,
		q.DocumentID, nullIfEmpty(up.CreatedBy)).Scan(&q.JobID); err != nil {
		return Queued{}, fmt.Errorf("enqueue job: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Queued{}, err
	}
	return q, nil
}

// duplicateOf is the tenant's document holding these bytes, if any. It looks
// at every document in the tenant, restricted ones included: one copy per
// workspace holds even when the uploader can't open the first one. ACL comes
// back with it so the handler names the document only to someone who can.
func duplicateOf(ctx context.Context, tx pgx.Tx, tenant, sha string) (*ErrDuplicate, error) {
	var d ErrDuplicate
	err := tx.QueryRow(ctx, `
		SELECT id, title, status, acl FROM documents
		WHERE tenant_id = $1 AND content_sha256 = $2`, tenant, sha).Scan(&d.ID, &d.Title, &d.Status, &d.ACL)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("enqueue duplicate check: %w", err)
	}
	return &d, nil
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
