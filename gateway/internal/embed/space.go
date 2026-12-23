package embed

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
)

// An embedding space is one model at one width (migration 00200, ADR-009).
// Vectors from two spaces are never compared; a tenant searches exactly one.
type Space struct {
	ID       int16
	Name     string
	Provider string
	// Model is what the provider is asked for; for the local sidecar it carries
	// the pinned revision ("MongoDB/mdbr-leaf-ir@<rev>"), which the sidecar
	// refuses to serve unless it is the one it loaded.
	Model       string
	Dim         int
	QueryPrefix string
	DocPrefix   string
	// The answer gate for this space (answer.Supported), measured per space
	// because cosine scales differ a lot between models.
	MinEvidenceScore float64
	MinCoverage      float64
	// Fingerprint is the canary text's vector, nil until the worker first
	// embeds in this space.
	Fingerprint []float32
}

// Providers (embedding_spaces.provider).
const (
	ProviderHashing = "hashing"
	ProviderLocal   = "local"
	ProviderOpenAI  = "openai"
	ProviderGemini  = "gemini"
)

// Well-known space ids, seeded by 00200.
const (
	SpaceHashing int16 = 0
	SpaceLeafIR  int16 = 1
	SpaceOpenAI  int16 = 2
	SpaceGemini  int16 = 3
)

// Width is the one vector width every space has (chunk_embeddings is
// halfvec(768)).
const Width = 768

// Canary is the text whose vector is a space's fingerprint. It must equal
// "canary" in contracts/embedding-leaf-ir.json (embed tests check), and the
// worker's copy in ingest/ingest/vectors.py.
const Canary = "Conduit embedding canary: refunds are issued within 30 days of the invoice date."

// HashingSpace is space 0 as seeded, for callers with no database row to read
// (tests, and a repository built without a resolver).
var HashingSpace = Space{
	ID: SpaceHashing, Name: "hashing-v1", Provider: ProviderHashing, Model: HashingModel, Dim: Width,
	MinEvidenceScore: 0.30, MinCoverage: 0.5,
}

// ErrUnavailable wraps every failure to embed a query: the sidecar or a
// provider is down, slow, misconfigured or refused the key. Retrieval treats
// it as "no vector channel" and degrades to keyword search; it never becomes
// a 500.
var ErrUnavailable = errors.New("embedder unavailable")

func unavailable(reason string, err error) error {
	if err == nil {
		return fmt.Errorf("%w: %s", ErrUnavailable, reason)
	}
	return fmt.Errorf("%w: %s: %w", ErrUnavailable, reason, err)
}

// QueryEmbedder embeds one search query in its space, prefix included.
type QueryEmbedder interface {
	EmbedQuery(ctx context.Context, text string) ([]float32, error)
}

// Resolved is a tenant's search space and how to embed a query in it.
type Resolved struct {
	Space Space
	Query QueryEmbedder
}

// Resolver picks a tenant's space. An error means the space could not be
// determined at all (the database); a space whose embedder is down still
// resolves, and its Query returns ErrUnavailable.
type Resolver interface {
	Resolve(ctx context.Context, tenant string) (Resolved, error)
}

// Static resolves every tenant to one space and embedder: tests, and the
// repository's default when no resolver is configured.
type Static struct {
	Space    Space
	Embedder Embedder
}

func (s Static) Resolve(context.Context, string) (Resolved, error) {
	return Resolved{Space: s.Space, Query: Prefixed(s.Space.QueryPrefix, s.Embedder)}, nil
}

// Prefixed embeds a query with the space's query prefix in front, and checks
// the width. Any error is ErrUnavailable.
func Prefixed(prefix string, e Embedder) QueryEmbedder { return prefixed{prefix: prefix, e: e} }

type prefixed struct {
	prefix string
	e      Embedder
}

func (p prefixed) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	vecs, err := p.e.Embed(ctx, []string{p.prefix + text})
	if err != nil {
		if errors.Is(err, ErrUnavailable) {
			return nil, err
		}
		return nil, unavailable(p.e.Model(), err)
	}
	if len(vecs) != 1 || len(vecs[0]) != Width {
		return nil, unavailable(p.e.Model(), errors.New("wrong vector shape"))
	}
	return vecs[0], nil
}

// NormaliseQuery collapses whitespace, so "refund  policy\n" and
// "refund policy" are one cache entry and one embedding.
func NormaliseQuery(text string) string { return strings.Join(strings.Fields(text), " ") }

// Cosine of two vectors of the same length; 0 if either is zero.
func Cosine(a, b []float32) float64 {
	if len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

// normalise scales v to unit length in place (a no-op for the zero vector).
// Providers asked for fewer dimensions than their native width (Gemini below
// 3072, OpenAI's Matryoshka truncation) don't always return unit vectors.
func normalise(v []float32) {
	var n float64
	for _, x := range v {
		n += float64(x) * float64(x)
	}
	if n == 0 {
		return
	}
	inv := 1 / math.Sqrt(n)
	for i := range v {
		v[i] = float32(float64(v[i]) * inv)
	}
}
