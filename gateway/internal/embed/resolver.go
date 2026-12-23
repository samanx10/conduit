package embed

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgvector/pgvector-go"
)

// BYOKSource builds a tenant's own provider client for a BYOK space. It
// returns ErrNoKey when the tenant has none, and the embedder's identity
// (provider, model, key's last four) for the cache key.
type BYOKSource interface {
	QueryEmbedder(ctx context.Context, tenant string, space Space) (Embedder, string, error)
}

// ErrNoKey means a tenant is on a BYOK space but has no key stored for it.
var ErrNoKey = errors.New("no embeddings key stored for this workspace")

// DBResolver reads embedding_spaces and each tenant's space from Postgres.
//
// The tenant's space is read on every search (one primary-key lookup), not
// cached: when a re-embed flips a tenant, the old space's vectors are deleted
// in the same transaction, so a stale mapping would search an empty space.
// The space rows themselves change only by migration or a calibration
// update, so they are cached for SpacesTTL.
type DBResolver struct {
	pool *pgxpool.Pool
	// Local is the sidecar client (EMBEDDER_URL); nil when none is configured.
	Local Embedder
	// BYOK builds per-tenant clients; nil, or AllowBYOK false, turns BYOK
	// spaces into "unavailable" (keyword-only search).
	BYOK      BYOKSource
	AllowBYOK bool
	Cache     *Cache
	SpacesTTL time.Duration

	hashing HashingEmbedder

	mu       sync.Mutex
	spaces   map[int16]Space
	loadedAt time.Time

	degraded atomic.Uint64
}

func NewDBResolver(pool *pgxpool.Pool) *DBResolver {
	return &DBResolver{pool: pool, hashing: NewHashing(Width), SpacesTTL: time.Minute, Cache: NewCache(10000)}
}

// Spaces returns every space, by id.
func (r *DBResolver) Spaces(ctx context.Context) (map[int16]Space, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.spaces != nil && time.Since(r.loadedAt) < r.SpacesTTL {
		return r.spaces, nil
	}
	spaces, err := LoadSpaces(ctx, r.pool)
	if err != nil {
		return nil, err
	}
	r.spaces, r.loadedAt = spaces, time.Now()
	return spaces, nil
}

// Forget drops the cached space rows (after a calibration update, in tests).
func (r *DBResolver) Forget() {
	r.mu.Lock()
	r.spaces = nil
	r.mu.Unlock()
}

// Querier is the slice of pgx the space loaders need (a pool or a tx).
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// LoadSpaces reads embedding_spaces.
func LoadSpaces(ctx context.Context, q Querier) (map[int16]Space, error) {
	rows, err := q.Query(ctx, `
		SELECT id, name, provider, model, dim, query_prefix, doc_prefix,
		       min_evidence_score, min_coverage, fingerprint
		FROM embedding_spaces`)
	if err != nil {
		return nil, fmt.Errorf("read embedding spaces: %w", err)
	}
	out := map[int16]Space{}
	for rows.Next() {
		var (
			s  Space
			fp *pgvector.HalfVector
		)
		var minScore, minCov float32
		if err := rows.Scan(&s.ID, &s.Name, &s.Provider, &s.Model, &s.Dim, &s.QueryPrefix, &s.DocPrefix,
			&minScore, &minCov, &fp); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read embedding spaces: %w", err)
		}
		// real is float4; round to 4 places so 0.3 reads back as 0.3.
		s.MinEvidenceScore = round4(minScore)
		s.MinCoverage = round4(minCov)
		if fp != nil {
			s.Fingerprint = fp.Slice()
		}
		out[s.ID] = s
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read embedding spaces: %w", err)
	}
	return out, nil
}

func round4(f float32) float64 {
	v, _ := strconv.ParseFloat(strconv.FormatFloat(float64(f), 'f', 4, 32), 64)
	return v
}

// TenantSpaces is which space a tenant searches now and, while a re-embed
// runs, which one it is moving to.
type TenantSpaces struct {
	Active int16
	Next   *int16
}

// TenantSpaceIDs reads a tenant's spaces; a tenant with no row (or no
// choice) is on settings.default_space.
func TenantSpaceIDs(ctx context.Context, q Querier, tenant string) (TenantSpaces, error) {
	var ts TenantSpaces
	err := q.QueryRow(ctx, `
		SELECT coalesce(t.embedding_space, s.default_space), t.embedding_space_next
		FROM settings s LEFT JOIN tenants t ON t.id = $1`, tenant).Scan(&ts.Active, &ts.Next)
	if err != nil {
		return TenantSpaces{}, fmt.Errorf("read tenant space: %w", err)
	}
	return ts, nil
}

// Resolve picks the tenant's space and its query embedder.
func (r *DBResolver) Resolve(ctx context.Context, tenant string) (Resolved, error) {
	ts, err := TenantSpaceIDs(ctx, r.pool, tenant)
	if err != nil {
		return Resolved{}, err
	}
	spaces, err := r.Spaces(ctx)
	if err != nil {
		return Resolved{}, err
	}
	space, ok := spaces[ts.Active]
	if !ok {
		return Resolved{}, fmt.Errorf("tenant space %d is not in embedding_spaces", ts.Active)
	}
	return Resolved{Space: space, Query: r.queryEmbedder(ctx, tenant, space)}, nil
}

func (r *DBResolver) queryEmbedder(ctx context.Context, tenant string, space Space) QueryEmbedder {
	switch space.Provider {
	case ProviderHashing:
		// In-process and instant: nothing to cache.
		return Prefixed(space.QueryPrefix, r.hashing)
	case ProviderLocal:
		if r.Local == nil {
			return failing{unavailable("EMBEDDER_URL is not set", nil)}
		}
		return r.Cache.Wrap(strconv.Itoa(int(space.ID)), Prefixed(space.QueryPrefix, r.withModel(space)))
	case ProviderOpenAI, ProviderGemini:
		if !r.AllowBYOK || r.BYOK == nil {
			return failing{unavailable("BYOK embeddings are turned off on this gateway", nil)}
		}
		e, identity, err := r.BYOK.QueryEmbedder(ctx, tenant, space)
		if err != nil {
			return failing{unavailable("workspace embeddings provider", err)}
		}
		return r.Cache.Wrap(fmt.Sprintf("%d|%s|%s", space.ID, tenant, identity), Prefixed(space.QueryPrefix, e))
	}
	return failing{unavailable("unknown provider "+space.Provider, nil)}
}

// withModel points the shared sidecar client at the space's pinned model.
func (r *DBResolver) withModel(space Space) Embedder {
	if o, ok := r.Local.(OpenAI); ok {
		o.ModelName = space.Model
		return o
	}
	return r.Local
}

// NoteDegraded counts one search that ran without its vector channel.
func (r *DBResolver) NoteDegraded() { r.degraded.Add(1) }

// Degraded is how many searches ran keyword-only since start.
func (r *DBResolver) Degraded() uint64 { return r.degraded.Load() }

type failing struct{ err error }

func (f failing) EmbedQuery(context.Context, string) ([]float32, error) { return nil, f.err }

// FingerprintOK is the canary check: cos(got, want) >= 0.999. ONNX Runtime
// floats differ in the last bits across CPUs and thread counts, so the check
// is a tolerance, never equality (ADR-009).
func FingerprintOK(got, want []float32) bool { return Cosine(got, want) >= 0.999 }

// CheckLocal embeds the canary with the sidecar and compares it with the
// space's stored fingerprint. It returns ErrUnavailable when the sidecar
// can't be reached (the gateway then runs degraded), ErrFingerprint when it
// answers with different vectors (a different model or revision: refuse to
// start), and nil when it matches or no fingerprint is stored yet.
func (r *DBResolver) CheckLocal(ctx context.Context, space Space) error {
	if r.Local == nil {
		return unavailable("EMBEDDER_URL is not set", nil)
	}
	vecs, err := r.withModel(space).Embed(ctx, []string{space.DocPrefix + Canary})
	if err != nil {
		return unavailable("embedder", err)
	}
	if len(vecs) != 1 {
		return unavailable("embedder", errors.New("no vector"))
	}
	if space.Fingerprint != nil && !FingerprintOK(vecs[0], space.Fingerprint) {
		return fmt.Errorf("%w: the embedder at EMBEDDER_URL returns different vectors for space %s than the ones stored (cosine %.4f); it is serving another model or revision",
			ErrFingerprint, space.Name, Cosine(vecs[0], space.Fingerprint))
	}
	return nil
}

// ErrFingerprint is a canary mismatch.
var ErrFingerprint = errors.New("embedding fingerprint mismatch")

// SpacesInUse is every space a tenant searches or is moving to, plus the
// instance default.
func SpacesInUse(ctx context.Context, q Querier) ([]int16, error) {
	rows, err := q.Query(ctx, `
		SELECT default_space FROM settings
		UNION SELECT embedding_space FROM tenants WHERE embedding_space IS NOT NULL
		UNION SELECT embedding_space_next FROM tenants WHERE embedding_space_next IS NOT NULL
		ORDER BY 1`)
	if err != nil {
		return nil, fmt.Errorf("spaces in use: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[int16])
}
