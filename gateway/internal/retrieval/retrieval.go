// Package retrieval reads chunks.
//
// Every read of chunks in the whole gateway goes through Repository.Search.
// That is the point: every isolation bug in a multi-tenant system is a query
// path that forgot the filter, so there is exactly one path, the tenant comes
// from the verified token, and the canary suite attacks it from the outside.
package retrieval

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgvector/pgvector-go"

	"github.com/samanx10/conduit/gateway/internal/embed"
)

// Scope is who is asking. It is built from verified token claims only.
type Scope struct {
	Tenant string
	// Groups the caller belongs to. A chunk with a non-empty ACL is visible
	// only if its list intersects these.
	Groups []string
}

type Query struct {
	Text  string
	Limit int
	// Mode selects the retrieval channel. Vector is the only one implemented
	// today; keyword and hybrid land with RRF fusion, and the debugger shows
	// all of them side by side for the same query.
	Mode Mode
}

type Mode string

const (
	ModeVector Mode = "vector"
)

type Hit struct {
	// ChunkID is the public citation id: "c_" + chunks.id (schema contract).
	ChunkID    string  `json:"chunk_id"`
	DocumentID string  `json:"document_id"`
	Title      string  `json:"title"`
	Text       string  `json:"text"`
	Page       *int    `json:"page"`
	Section    *string `json:"section"`
	// Score is cosine similarity in [0,1] for vector mode. It is comparable
	// within one channel only; fused scores are ranks, not confidence.
	Score float64 `json:"score"`
}

var ErrNoTenant = errors.New("scope has no tenant")

type Repository struct {
	pool     *pgxpool.Pool
	embedder embed.Embedder
}

func NewRepository(pool *pgxpool.Pool, embedder embed.Embedder) *Repository {
	return &Repository{pool: pool, embedder: embedder}
}

const defaultLimit = 10

func (r *Repository) Search(ctx context.Context, scope Scope, q Query) ([]Hit, error) {
	// A caller with no tenant can never see a chunk. Failing closed here means
	// a missing claim can't turn into a cross-tenant read further down.
	if scope.Tenant == "" {
		return nil, ErrNoTenant
	}
	limit := q.Limit
	if limit <= 0 || limit > 50 {
		limit = defaultLimit
	}

	vectors, err := r.embedder.Embed(ctx, []string{q.Text})
	if err != nil {
		return nil, fmt.Errorf("embed query: %w", err)
	}

	groups := scope.Groups
	if groups == nil {
		groups = []string{}
	}

	// cardinality(acl) = 0 means "everyone in the tenant"; otherwise the
	// caller's groups must overlap the chunk's allow-list.
	rows, err := r.pool.Query(ctx, `
		SELECT c.id, c.document_id, d.title, c.text, c.page, c.section,
		       1 - (c.embedding <=> $1) AS score
		FROM chunks c
		JOIN documents d ON d.id = c.document_id
		WHERE c.tenant_id = $2
		  AND (cardinality(c.acl) = 0 OR c.acl && $3::text[])
		  AND d.status = 'ready'
		ORDER BY c.embedding <=> $1
		LIMIT $4`,
		pgvector.NewVector(vectors[0]), scope.Tenant, groups, limit)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	defer rows.Close()

	var hits []Hit
	for rows.Next() {
		var (
			id  int64
			hit Hit
		)
		if err := rows.Scan(&id, &hit.DocumentID, &hit.Title, &hit.Text, &hit.Page, &hit.Section, &hit.Score); err != nil {
			return nil, fmt.Errorf("scan: %w", err)
		}
		hit.ChunkID = ChunkID(id)
		hits = append(hits, hit)
	}
	return hits, rows.Err()
}

// ChunkID formats the public citation id. Both languages depend on this shape.
func ChunkID(id int64) string { return fmt.Sprintf("c_%d", id) }
