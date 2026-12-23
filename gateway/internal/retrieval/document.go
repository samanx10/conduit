package retrieval

import (
	"context"
	"fmt"
)

// MaxDocumentPassages caps one page of a document's passages.
const MaxDocumentPassages = 200

// DocumentPassages lists one document's chunks in order, for the document
// detail page, through scopedQuery like every other chunk read: a document of
// another tenant, one the caller's groups can't read and one that isn't ready
// all come back empty. Pages are keyset on the chunk id (ids grow in chunk
// order within one ingest); afterID 0 is the first page.
func (r *Repository) DocumentPassages(ctx context.Context, scope Scope, documentID string, afterID int64, limit int) ([]Hit, error) {
	if scope.Tenant == "" {
		return nil, ErrNoTenant
	}
	if limit <= 0 || limit > MaxDocumentPassages {
		limit = MaxDocumentPassages
	}
	hits, err := r.scopedQuery(ctx, scope, `
		SELECT id, document_id, title, text, page, section, 0::float8 AS score
		FROM visible WHERE document_id = $3::uuid AND id > $4
		ORDER BY id LIMIT $5`, documentID, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("document passages: %w", err)
	}
	return hits, nil
}
