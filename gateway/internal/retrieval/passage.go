package retrieval

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ErrNotFound covers a chunk that does not exist and a chunk the scope may not
// read. The caller cannot tell the two apart, so a guessed id from another
// tenant reveals nothing, not even that it exists.
var ErrNotFound = errors.New("passage not found")

// Passage fetches one chunk by its citation id (c_<id>), through scopedQuery,
// the same tenant + ACL + ready filter every other chunk read uses.
func (r *Repository) Passage(ctx context.Context, scope Scope, chunkID string) (Hit, error) {
	if scope.Tenant == "" {
		return Hit{}, ErrNoTenant
	}
	id, err := ParseChunkID(chunkID)
	if err != nil {
		return Hit{}, ErrNotFound
	}
	hits, err := r.scopedQuery(ctx, scope, `
		SELECT id, document_id, title, text, page, section, 1::float8 AS score
		FROM visible WHERE id = $3`, id)
	if err != nil {
		return Hit{}, fmt.Errorf("passage: %w", err)
	}
	if len(hits) == 0 {
		return Hit{}, ErrNotFound
	}
	return hits[0], nil
}

// ParseChunkID is the inverse of ChunkID.
func ParseChunkID(s string) (int64, error) {
	rest, ok := strings.CutPrefix(s, "c_")
	if !ok {
		return 0, fmt.Errorf("chunk id %q: missing c_ prefix", s)
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("chunk id %q: not a positive integer", s)
	}
	return id, nil
}
