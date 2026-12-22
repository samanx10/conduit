// Package embed turns text into the vectors stored in chunks.embedding.
//
// The corpus is embedded by the Python worker and queries are embedded here, so
// the two implementations must agree exactly. They are pinned by the golden
// fixture in contracts/embedding-hashing-v1.json, which both test suites read.
package embed

import (
	"context"
	"hash/fnv"
	"math"
	"strings"
	"unicode"
)

// Embedder is the seam another embeddings model slots into (deferred, ADR-007):
// same interface, a model name in the settings row, and a re-embed of the corpus.
type Embedder interface {
	Model() string
	Dim() int
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// HashingEmbedder is a deterministic lexical embedder: the hashing trick over
// token counts with sublinear term frequency, L2 normalised.
//
// It is not semantic, so it cannot match a paraphrase that shares no words.
// What it buys is that ingestion, retrieval and every eval run offline, in CI
// and on a laptop with no cloud credentials, which is worth more at this stage
// than paraphrase recall. Because it is a real lexical signal (not random
// noise), recall numbers measured against it are meaningful as a baseline for
// the hybrid comparison, and the vector channel is the one that gets replaced.
type HashingEmbedder struct{ dim int }

const HashingModel = "hashing-v1"

func NewHashing(dim int) HashingEmbedder { return HashingEmbedder{dim: dim} }

func (h HashingEmbedder) Model() string { return HashingModel }
func (h HashingEmbedder) Dim() int      { return h.dim }

func (h HashingEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = h.EmbedOne(t)
	}
	return out, nil
}

func (h HashingEmbedder) EmbedOne(text string) []float32 {
	counts := map[string]int{}
	for _, tok := range Tokenize(text) {
		counts[tok]++
	}

	acc := make([]float64, h.dim)
	for tok, n := range counts {
		// Sublinear term frequency: the tenth occurrence of a word says much
		// less than the second, and long chunks should not dominate.
		weight := 1 + math.Log(float64(n))
		slot, sign := bucket(tok, h.dim)
		acc[slot] += sign * weight
	}

	var norm float64
	for _, v := range acc {
		norm += v * v
	}
	norm = math.Sqrt(norm)

	vec := make([]float32, h.dim)
	if norm == 0 {
		// An empty or symbol-only chunk. Cosine distance to anything is
		// undefined, so leave it at zero and let it rank last.
		return vec
	}
	for i, v := range acc {
		vec[i] = float32(v / norm)
	}
	return vec
}

// Tokenize splits on anything that is not a letter or a digit, after
// lowercasing. Python's re.findall(r"[^\W_]+", text.lower()) does the same.
func Tokenize(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// bucket maps a token to a slot and a sign. The sign is the standard hashing
// trick: it makes collisions cancel out on average instead of always adding up.
func bucket(token string, dim int) (int, float64) {
	h := fnv.New64a()
	h.Write([]byte(token))
	sum := h.Sum64()
	sign := 1.0
	if sum>>63&1 == 1 {
		sign = -1.0
	}
	return int(sum % uint64(dim)), sign
}
