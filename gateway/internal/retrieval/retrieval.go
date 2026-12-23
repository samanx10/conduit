// Package retrieval reads chunks.
//
// Every read of chunks in the whole gateway goes through scopedQuery. That is
// the point: every isolation bug in a multi-tenant system is a query path that
// forgot the filter, so there is exactly one place the tenant and ACL filter is
// written, the tenant comes from the verified token, and the canary suite
// attacks it from the outside. The vector and keyword channels, the fused
// ranking and the debugger all read through it.
package retrieval

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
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
	// Mode selects the retrieval channel. The zero value is hybrid, the
	// production ranking, so callers that don't care get the best one.
	Mode Mode
}

type Mode string

const (
	ModeVector  Mode = "vector"
	ModeKeyword Mode = "keyword"
	ModeHybrid  Mode = "hybrid"
)

// ParseMode maps a request value to a Mode. Empty means hybrid.
func ParseMode(v string) (Mode, error) {
	switch Mode(v) {
	case "", ModeHybrid:
		return ModeHybrid, nil
	case ModeVector, ModeKeyword:
		return Mode(v), nil
	}
	return "", fmt.Errorf("unknown mode %q (want vector, keyword or hybrid)", v)
}

type Hit struct {
	// ChunkID is the public citation id: "c_" + chunks.id (schema contract).
	ChunkID    string  `json:"chunk_id"`
	DocumentID string  `json:"document_id"`
	Title      string  `json:"title"`
	Text       string  `json:"text"`
	Page       *int    `json:"page"`
	Section    *string `json:"section"`
	// Score is comparable within one channel only: cosine similarity in [0,1]
	// for vector, ts_rank_cd for keyword, the RRF sum for hybrid. A fused
	// score is a rank signal, not a confidence.
	Score float64 `json:"score"`
	// VectorScore is the chunk's cosine similarity to the query when the
	// vector channel returned it. The answer path uses it as its evidence
	// signal, because it is the one score with a fixed scale.
	VectorScore *float64 `json:"vector_score,omitempty"`

	id int64
}

var ErrNoTenant = errors.New("scope has no tenant")

type Repository struct {
	pool       *pgxpool.Pool
	embedder   embed.Embedder
	textConfig string
	rrfK       int
	reranker   Reranker
}

type Option func(*Repository)

// WithTextSearchConfig sets the Postgres text-search config used to parse
// keyword queries. It must be the one chunks.tsv is built with, which the
// gateway checks against the settings row at startup.
func WithTextSearchConfig(name string) Option { return func(r *Repository) { r.textConfig = name } }

// WithRRFK sets the RRF constant. 60 is the value from the original paper and
// the usual default; see ADR-005.
func WithRRFK(k int) Option {
	return func(r *Repository) {
		if k > 0 {
			r.rrfK = k
		}
	}
}

// WithReranker turns on a second-stage reranker for the debugger's fourth
// column. Off (nil) by default.
func WithReranker(rr Reranker) Option { return func(r *Repository) { r.reranker = rr } }

func NewRepository(pool *pgxpool.Pool, embedder embed.Embedder, opts ...Option) *Repository {
	r := &Repository{pool: pool, embedder: embedder, textConfig: "english", rrfK: DefaultRRFK}
	for _, o := range opts {
		o(r)
	}
	return r
}

const (
	defaultLimit = 10
	maxLimit     = 50
	// Each channel contributes this many candidates to the fusion, so a chunk
	// ranked 30th by one channel and 2nd by the other can still win.
	candidatesPerChannel = 50
)

func clampLimit(n int) int {
	if n <= 0 || n > maxLimit {
		return defaultLimit
	}
	return n
}

// Search returns the top chunks for one query in the requested mode.
func (r *Repository) Search(ctx context.Context, scope Scope, q Query) ([]Hit, error) {
	if scope.Tenant == "" {
		return nil, ErrNoTenant
	}
	mode, err := ParseMode(string(q.Mode))
	if err != nil {
		return nil, err
	}
	limit := clampLimit(q.Limit)

	switch mode {
	case ModeVector:
		return r.vector(ctx, scope, q.Text, limit)
	case ModeKeyword:
		return r.keyword(ctx, scope, q.Text, limit)
	default:
		vec, kw, err := r.channels(ctx, scope, q.Text, max(limit, candidatesPerChannel))
		if err != nil {
			return nil, err
		}
		return truncate(Fuse(r.rrfK, vec, kw), limit), nil
	}
}

func (r *Repository) channels(ctx context.Context, scope Scope, text string, n int) (vec, kw []Hit, err error) {
	if vec, err = r.vector(ctx, scope, text, n); err != nil {
		return nil, nil, err
	}
	if kw, err = r.keyword(ctx, scope, text, n); err != nil {
		return nil, nil, err
	}
	return vec, kw, nil
}

func truncate(h []Hit, n int) []Hit {
	if len(h) > n {
		return h[:n]
	}
	return h
}

func (r *Repository) vector(ctx context.Context, scope Scope, text string, limit int) ([]Hit, error) {
	vectors, err := r.embedder.Embed(ctx, []string{text})
	if err != nil {
		return nil, fmt.Errorf("embed query: %w", err)
	}
	// A query with no terms ("*", punctuation) embeds to the zero vector, whose
	// cosine distance to everything is NaN: no direction, so no vector hits,
	// the same as the keyword channel's empty tsquery. (A NaN score also can't
	// be encoded as JSON, which made /v1/search answer 200 with an empty body.)
	// The same goes for a stored chunk with no terms, hence the vector_norm
	// filter: it is checked per row and leaves the ORDER BY to the index.
	if isZero(vectors[0]) {
		return nil, nil
	}
	hits, err := r.scopedQuery(ctx, scope, `
		SELECT id, document_id, title, text, page, section, 1 - (embedding <=> $3) AS score
		FROM visible
		WHERE vector_norm(embedding) > 0
		ORDER BY embedding <=> $3, id
		LIMIT $4`,
		pgvector.NewVector(vectors[0]), limit)
	if err != nil {
		return nil, fmt.Errorf("vector search: %w", err)
	}
	for i := range hits {
		s := hits[i].Score
		hits[i].VectorScore = &s
	}
	return hits, nil
}

func (r *Repository) keyword(ctx context.Context, scope Scope, text string, limit int) ([]Hit, error) {
	q := KeywordQuery(text)
	if q == "" {
		return nil, nil
	}
	// websearch_to_tsquery never raises on user input, unlike to_tsquery, and
	// the query string is built so every term is OR-ed (see KeywordQuery).
	// ts_rank_cd with normalisation 1 divides by log(length), so a long chunk
	// that mentions a term once doesn't beat a short one about it.
	hits, err := r.scopedQuery(ctx, scope, `
		SELECT id, document_id, title, text, page, section, ts_rank_cd(tsv, q, 1) AS score
		FROM visible, websearch_to_tsquery($3::regconfig, $4) AS q
		WHERE tsv @@ q
		ORDER BY score DESC, id
		LIMIT $5`,
		r.textConfig, q, limit)
	if err != nil {
		return nil, fmt.Errorf("keyword search: %w", err)
	}
	return hits, nil
}

// visibleChunks is the tenant and ACL filter, written once. $1 is the tenant,
// $2 the caller's groups. cardinality(acl) = 0 means "everyone in the
// tenant"; otherwise the caller's groups must overlap the chunk's allow-list.
// Only chunks of ready documents are visible.
const visibleChunks = `
	SELECT c.id, c.document_id, d.title, c.text, c.page, c.section, c.embedding, c.tsv
	FROM chunks c
	JOIN documents d ON d.id = c.document_id
	WHERE c.tenant_id = $1
	  AND (cardinality(c.acl) = 0 OR c.acl && $2::text[])
	  AND d.status = 'ready'`

// scopedQuery is the one tenant + ACL function every chunk read goes through.
// The caller's SQL reads from the CTE `visible` and numbers its own arguments
// from $3; it must select id, document_id, title, text, page, section, score.
// There is no way to reach the chunks table from here without the filter.
func (r *Repository) scopedQuery(ctx context.Context, scope Scope, sql string, args ...any) ([]Hit, error) {
	// A caller with no tenant can never see a chunk. Failing closed here means
	// a missing claim can't turn into a cross-tenant read further down.
	if scope.Tenant == "" {
		return nil, ErrNoTenant
	}
	groups := scope.Groups
	if groups == nil {
		groups = []string{}
	}
	all := append([]any{scope.Tenant, groups}, args...)
	rows, err := r.pool.Query(ctx, "WITH visible AS ("+visibleChunks+")\n"+sql, all...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Hit, error) {
		var h Hit
		if err := row.Scan(&h.id, &h.DocumentID, &h.Title, &h.Text, &h.Page, &h.Section, &h.Score); err != nil {
			return Hit{}, err
		}
		h.ChunkID = ChunkID(h.id)
		return h, nil
	})
}

// ChunkID formats the public citation id. Both languages depend on this shape.
func ChunkID(id int64) string { return fmt.Sprintf("c_%d", id) }

func isZero(v []float32) bool {
	for _, x := range v {
		if x != 0 {
			return false
		}
	}
	return true
}
