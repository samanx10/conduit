package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Deleted is what DeleteDocument removed.
type Deleted struct {
	ID        string
	Title     string
	SourceURI string
	Chunks    int
	// StorageDeletion is the outbox row for the stored bytes.
	StorageDeletion int64
}

// storageLease is how long the request that deleted a document has to remove
// its object before the sweeper may try too.
const storageLease = 5 * time.Minute

// DeleteDocument removes one document of the caller's tenant, its chunks and
// embeddings and its ingest jobs, in one transaction that also writes the
// trace (document_deletions) and the outbox row for its stored bytes
// (storage_deletions). Search, the debugger, answers and get_passage read
// chunks, so the document is gone from all of them when this commits.
//
// The ingest jobs are locked before the document, the order the worker takes
// them in (its fence locks the job, then its writes touch the document), so a
// delete and an in-flight ingest wait for each other instead of deadlocking.
// A worker that is mid-document when the delete commits finds its job gone:
// its next fenced write raises LeaseLost and it writes nothing more.
func (s *Store) DeleteDocument(ctx context.Context, tenant string, groups []string, id, actor string) (Deleted, error) {
	if tenant == "" {
		return Deleted{}, fmt.Errorf("delete document: no tenant")
	}
	// ErrNotFound covers another tenant's id and a group-restricted one too,
	// so the answer says nothing about whether the id exists.
	if !uuidPattern.MatchString(id) {
		return Deleted{}, ErrNotFound
	}
	if groups == nil {
		groups = []string{}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Deleted{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	// The same tenant + ACL rule as the listing: a document the caller can't
	// see is one the caller can't delete.
	var visible bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM documents
			WHERE id = $1 AND tenant_id = $2
			  AND (cardinality(acl) = 0 OR acl && $3::text[]))`,
		id, tenant, groups).Scan(&visible); err != nil {
		return Deleted{}, fmt.Errorf("delete document: %w", err)
	}
	if !visible {
		return Deleted{}, ErrNotFound
	}
	if _, err := tx.Exec(ctx, `SELECT id FROM ingest_jobs WHERE document_id = $1 FOR UPDATE`, id); err != nil {
		return Deleted{}, fmt.Errorf("delete document lock jobs: %w", err)
	}

	// The statement snapshot is taken before the delete cascades, so the
	// count is of the chunks this delete removes.
	d := Deleted{ID: id}
	var mime string
	var size int64
	err = tx.QueryRow(ctx, `
		WITH gone AS (
			DELETE FROM documents WHERE id = $1 AND tenant_id = $2
			RETURNING title, source_uri, mime, size_bytes
		)
		SELECT g.title, g.source_uri, g.mime, g.size_bytes,
		       (SELECT count(*) FROM chunks WHERE document_id = $1)::int
		FROM gone g`, id, tenant).Scan(&d.Title, &d.SourceURI, &mime, &size, &d.Chunks)
	if errors.Is(err, pgx.ErrNoRows) {
		// Deleted by a concurrent request after the check above.
		return Deleted{}, ErrNotFound
	}
	if err != nil {
		return Deleted{}, fmt.Errorf("delete document: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO document_deletions (tenant_id, document_id, title, mime, size_bytes, chunks, actor)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		tenant, id, d.Title, mime, size, d.Chunks, actor); err != nil {
		return Deleted{}, fmt.Errorf("delete document trace: %w", err)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO storage_deletions (tenant_id, source_uri, not_before)
		VALUES ($1, $2, now() + make_interval(secs => $3))
		RETURNING id`, tenant, d.SourceURI, storageLease.Seconds()).Scan(&d.StorageDeletion); err != nil {
		return Deleted{}, fmt.Errorf("delete document outbox: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Deleted{}, err
	}
	return d, nil
}

// StorageDeletion is one stored object still to be removed.
type StorageDeletion struct {
	ID        int64
	SourceURI string
}

// DueStorageDeletions takes up to limit outbox rows whose time has come and
// leases them (pushes not_before forward) in the same statement, so another
// gateway instance sweeping at the same moment takes different rows.
func (s *Store) DueStorageDeletions(ctx context.Context, limit int) ([]StorageDeletion, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE storage_deletions SET not_before = now() + make_interval(secs => $2)
		WHERE id IN (
			SELECT id FROM storage_deletions
			WHERE not_before <= now()
			ORDER BY not_before, id
			FOR UPDATE SKIP LOCKED
			LIMIT $1)
		RETURNING id, source_uri`, limit, storageLease.Seconds())
	if err != nil {
		return nil, fmt.Errorf("due storage deletions: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (StorageDeletion, error) {
		var d StorageDeletion
		return d, row.Scan(&d.ID, &d.SourceURI)
	})
}

// FinishStorageDeletion drops the outbox row once the object is gone.
func (s *Store) FinishStorageDeletion(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM storage_deletions WHERE id = $1`, id)
	return err
}

// RetryStorageDeletion records a failed attempt and backs off: 30 s, doubling
// per attempt, at most 6 h. The row is never dropped on failure: an object
// that outlives its document is exactly what this table exists to prevent.
func (s *Store) RetryStorageDeletion(ctx context.Context, id int64, reason string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE storage_deletions
		SET attempts = attempts + 1, last_error = left($2, 500),
		    not_before = now() + make_interval(secs => LEAST(30 * power(2, LEAST(attempts, 20)), 21600))
		WHERE id = $1`, id, reason)
	return err
}
