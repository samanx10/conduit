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
}

// Documents lists one tenant's documents. The tenant comes from a verified
// token claim; there is no parameter that lets a caller ask for another one.
func (s *Store) Documents(ctx context.Context, tenant string, limit int) ([]Document, error) {
	if tenant == "" {
		return nil, fmt.Errorf("documents: no tenant")
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `
		SELECT d.id, d.title, d.status, d.page_count, d.quality, d.error, d.created_at,
		       (SELECT count(*) FROM chunks c WHERE c.document_id = d.id) AS chunks
		FROM documents d
		WHERE d.tenant_id = $1
		ORDER BY d.created_at DESC
		LIMIT $2`, tenant, limit)
	if err != nil {
		return nil, fmt.Errorf("documents: %w", err)
	}
	defer rows.Close()

	out := []Document{}
	for rows.Next() {
		var d Document
		if err := rows.Scan(&d.ID, &d.Title, &d.Status, &d.PageCount, &d.Quality, &d.Error, &d.CreatedAt, &d.Chunks); err != nil {
			return nil, fmt.Errorf("documents scan: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
