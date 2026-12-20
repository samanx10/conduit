package store

import (
	"context"
	"fmt"
	"time"
)

// Document is the admin view of one ingested file.
type Document struct {
	ID        string         `json:"id"`
	Title     string         `json:"title"`
	Status    string         `json:"status"`
	PageCount *int           `json:"page_count"`
	Chunks    int            `json:"chunks"`
	Quality   map[string]any `json:"quality"`
	Error     *string        `json:"error"`
	CreatedAt time.Time      `json:"created_at"`
	// The latest ingest job: queued, running, done or failed, with the
	// worker's reason when it failed.
	JobStatus *string `json:"job_status"`
	JobError  *string `json:"job_error"`
}

// Documents lists the documents of one tenant that the caller's groups may
// read: the same rule as for chunks (an empty ACL means everyone in the
// tenant). Tenant and groups come from a verified token; there is no
// parameter that lets a caller ask for another tenant.
func (s *Store) Documents(ctx context.Context, tenant string, groups []string, limit int) ([]Document, error) {
	if tenant == "" {
		return nil, fmt.Errorf("documents: no tenant")
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if groups == nil {
		groups = []string{}
	}
	rows, err := s.pool.Query(ctx, `
		SELECT d.id, d.title, d.status, d.page_count, d.quality, d.error, d.created_at,
		       (SELECT count(*) FROM chunks c WHERE c.document_id = d.id) AS chunks,
		       j.status, j.last_error
		FROM documents d
		LEFT JOIN LATERAL (
			SELECT status, last_error FROM ingest_jobs
			WHERE document_id = d.id ORDER BY id DESC LIMIT 1
		) j ON true
		WHERE d.tenant_id = $1
		  AND (cardinality(d.acl) = 0 OR d.acl && $3::text[])
		ORDER BY d.created_at DESC
		LIMIT $2`, tenant, limit, groups)
	if err != nil {
		return nil, fmt.Errorf("documents: %w", err)
	}
	defer rows.Close()

	out := []Document{}
	for rows.Next() {
		var d Document
		if err := rows.Scan(&d.ID, &d.Title, &d.Status, &d.PageCount, &d.Quality, &d.Error, &d.CreatedAt, &d.Chunks, &d.JobStatus, &d.JobError); err != nil {
			return nil, fmt.Errorf("documents scan: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
