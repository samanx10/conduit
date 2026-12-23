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
	"log/slog"
	"sort"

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
	spaces     embed.Resolver
	textConfig string
	rrfK       int
	reranker   Reranker
	efSearch   int
	log        *slog.Logger
	// onDegraded is called once per search that ran without its vector
	// channel (a metric); nil is fine.
	onDegraded func()
	// testGUCs are extra planner settings for the search transaction, set
	// only by this package's tests (to force the HNSW path).
	testGUCs [][2]string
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

// WithSpaces sets how a tenant's embedding space and query embedder are
// found (embed.DBResolver in the gateway). Without it every tenant searches
// space 0 with the embedder given to NewRepository.
func WithSpaces(res embed.Resolver) Option { return func(r *Repository) { r.spaces = res } }

// WithEFSearch sets hnsw.ef_search for the vector query (RETRIEVAL_EF_SEARCH).
func WithEFSearch(n int) Option {
	return func(r *Repository) {
		if n > 0 {
			r.efSearch = n
		}
	}
}

// WithLogger sets where degraded searches are logged.
func WithLogger(l *slog.Logger) Option { return func(r *Repository) { r.log = l } }

// WithDegradedHook is called once for every search that ran keyword-only.
func WithDegradedHook(f func()) Option { return func(r *Repository) { r.onDegraded = f } }

// DefaultEFSearch is hnsw.ef_search per search: the candidate list the HNSW
// scan keeps. pgvector's default is 40; 100 costs a little latency for better
// recall, and iterative scan (below) keeps going past it when filters drop rows.
const DefaultEFSearch = 100

func NewRepository(pool *pgxpool.Pool, embedder embed.Embedder, opts ...Option) *Repository {
	r := &Repository{
		pool: pool, textConfig: "english", rrfK: DefaultRRFK, efSearch: DefaultEFSearch, log: slog.Default(),
		spaces: embed.Static{Space: embed.HashingSpace, Embedder: embedder},
	}
	for _, o := range opts {
		o(r)
	}
	return r
}

// ErrVectorUnavailable marks a search whose vector channel could not run
// because the query could not be embedded. Search and Debug never return it:
// they degrade to the keyword channel and say so (Result.Degraded).
var ErrVectorUnavailable = errors.New("vector channel unavailable")

// Result is a search with what produced it: the tenant's embedding space,
// its answer gate, and whether the vector channel was skipped.
type Result struct {
	Hits []Hit
	// Space is the embedding space's name ("leaf-ir-768").
	Space string
	// Degraded is true when the query could not be embedded (embedder down,
	// slow or refusing the key), so only the keyword channel ran.
	Degraded bool
	// MinScore and MinCoverage are the space's evidence gate (answer.Supported).
	MinScore    float64
	MinCoverage float64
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
	res, err := r.SearchInfo(ctx, scope, q)
	return res.Hits, err
}

// SearchInfo is Search plus the space it ran in and whether it degraded.
// When the query can't be embedded, vector mode returns no hits and hybrid
// is keyword-only; neither is an error.
func (r *Repository) SearchInfo(ctx context.Context, scope Scope, q Query) (Result, error) {
	if scope.Tenant == "" {
		return Result{}, ErrNoTenant
	}
	mode, err := ParseMode(string(q.Mode))
	if err != nil {
		return Result{}, err
	}
	limit := clampLimit(q.Limit)
	res := Result{}

	if mode == ModeKeyword {
		// No embedding needed; still report the space for the UI.
		sp, err := r.spaces.Resolve(ctx, scope.Tenant)
		if err != nil {
			return Result{}, err
		}
		res.setSpace(sp.Space)
		res.Hits, err = r.keyword(ctx, scope, q.Text, limit)
		return res, err
	}

	n := limit
	if mode == ModeHybrid {
		n = max(limit, candidatesPerChannel)
	}
	vec, sp, err := r.vectorChannel(ctx, scope, q.Text, n)
	if err != nil && !errors.Is(err, ErrVectorUnavailable) {
		return Result{}, err
	}
	res.setSpace(sp)
	res.Degraded = err != nil
	if mode == ModeVector {
		res.Hits = vec
		return res, nil
	}
	kw, err := r.keyword(ctx, scope, q.Text, n)
	if err != nil {
		return Result{}, err
	}
	res.Hits = truncate(Fuse(r.rrfK, vec, kw), limit)
	return res, nil
}

func (res *Result) setSpace(sp embed.Space) {
	res.Space, res.MinScore, res.MinCoverage = sp.Name, sp.MinEvidenceScore, sp.MinCoverage
}

// vectorChannel resolves the tenant's space and runs the vector query in it.
// It returns ErrVectorUnavailable (with the space) when the query could not
// be embedded, and logs and counts that once.
func (r *Repository) vectorChannel(ctx context.Context, scope Scope, text string, n int) ([]Hit, embed.Space, error) {
	sp, err := r.spaces.Resolve(ctx, scope.Tenant)
	if err != nil {
		return nil, embed.Space{}, err
	}
	hits, err := r.vector(ctx, scope, sp, text, n)
	if errors.Is(err, ErrVectorUnavailable) {
		r.log.WarnContext(ctx, "search degraded to keyword only", "tenant", scope.Tenant, "space", sp.Space.Name, "error", err)
		if r.onDegraded != nil {
			r.onDegraded()
		}
	}
	return hits, sp.Space, err
}

func truncate(h []Hit, n int) []Hit {
	if len(h) > n {
		return h[:n]
	}
	return h
}

func (r *Repository) vector(ctx context.Context, scope Scope, sp embed.Resolved, text string, limit int) ([]Hit, error) {
	vec, err := sp.Query.EmbedQuery(ctx, embed.NormaliseQuery(text))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrVectorUnavailable, err)
	}
	// A query with no terms ("*", punctuation) embeds to the zero vector, whose
	// cosine distance to everything is NaN: no direction, so no vector hits,
	// the same as the keyword channel's empty tsquery. (A NaN score also can't
	// be encoded as JSON, which made /v1/search answer 200 with an empty body.)
	// The same goes for a stored chunk with no terms, hence the l2_norm
	// filter: it is checked per row and leaves the ORDER BY to the index.
	if isZero(vec) {
		return nil, nil
	}
	// The space id is a literal, not a parameter: the partial HNSW index of
	// each space (WHERE space = N, migration 00200) only matches a constant.
	// It is a smallint read from embedding_spaces, never request input.
	sql := fmt.Sprintf(`
		SELECT v.id, v.document_id, v.title, v.text, v.page, v.section, 1 - (e.embedding <=> $3::halfvec) AS score
		FROM visible v
		JOIN chunk_embeddings e ON e.chunk_id = v.id
		WHERE e.space = %d AND e.tenant_id = $1 AND l2_norm(e.embedding) > 0
		ORDER BY e.embedding <=> $3::halfvec, v.id
		LIMIT $4`, sp.Space.ID)
	var hits []Hit
	err = r.searchTx(ctx, func(tx pgx.Tx) error {
		var err error
		hits, err = r.scopedQueryWith(ctx, tx, scope, sql, pgvector.NewHalfVector(vec), limit)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("vector search: %w", err)
	}
	// relaxed_order may return rows slightly out of distance order; put them
	// back (ties by id, as the SQL orders them).
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].id < hits[j].id
	})
	for i := range hits {
		s := hits[i].Score
		hits[i].VectorScore = &s
	}
	return hits, nil
}

// searchTx runs the vector query in a transaction with the HNSW settings it
// needs. hnsw.iterative_scan = relaxed_order (pgvector >= 0.8) makes the index
// scan keep going until LIMIT rows have passed the tenant and ACL filter: a
// small tenant beside millions of other tenants' chunks used to get its
// ef_search candidates filtered away and an empty vector channel (ADR-008).
func (r *Repository) searchTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read-only; nothing to keep
	settings := append([][2]string{
		{"hnsw.ef_search", fmt.Sprint(r.efSearch)},
		{"hnsw.iterative_scan", "relaxed_order"},
	}, r.testGUCs...)
	for _, kv := range settings {
		if _, err := tx.Exec(ctx, `SELECT set_config($1, $2, true)`, kv[0], kv[1]); err != nil {
			return fmt.Errorf("set %s: %w", kv[0], err)
		}
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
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
	SELECT c.id, c.document_id, d.title, c.text, c.page, c.section, c.tsv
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
	return r.scopedQueryWith(ctx, r.pool, scope, sql, args...)
}

// querier is a pool or a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// scopedQueryWith is scopedQuery on a given pool or transaction (the vector
// query runs in one, for its SET LOCALs). Same filter, same contract.
func (r *Repository) scopedQueryWith(ctx context.Context, q querier, scope Scope, sql string, args ...any) ([]Hit, error) {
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
	rows, err := q.Query(ctx, "WITH visible AS ("+visibleChunks+")\n"+sql, all...)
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
