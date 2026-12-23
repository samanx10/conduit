package retrieval

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// DefaultRRFK is the k in 1 / (k + rank). 60 is the constant from Cormack,
// Clarke and Buettcher (2009) and the common default: large enough that the
// difference between rank 1 and rank 5 in one channel doesn't drown out
// agreement between channels. ADR-005 records why it is not tuned yet.
const DefaultRRFK = 60

// Fuse merges ranked lists with reciprocal rank fusion. Each list contributes
// 1 / (k + rank) for every chunk it contains, ranks starting at 1. Scores from
// different channels are never compared directly, which is the point: cosine
// similarity and ts_rank_cd live on unrelated scales.
//
// Ties break on the better single-channel rank, then on chunk id, so the
// order is deterministic. The returned hits carry the fused score; their
// VectorScore is kept when the vector channel saw them.
func Fuse(k int, lists ...[]Hit) []Hit {
	if k <= 0 {
		k = DefaultRRFK
	}
	type acc struct {
		hit      Hit
		score    float64
		bestRank int
	}
	byID := map[string]*acc{}
	var order []string
	for _, list := range lists {
		for i, h := range list {
			rank := i + 1
			a, ok := byID[h.ChunkID]
			if !ok {
				a = &acc{hit: h, bestRank: rank}
				byID[h.ChunkID] = a
				order = append(order, h.ChunkID)
			}
			if a.hit.VectorScore == nil && h.VectorScore != nil {
				a.hit.VectorScore = h.VectorScore
			}
			a.score += 1 / float64(k+rank)
			if rank < a.bestRank {
				a.bestRank = rank
			}
		}
	}
	out := make([]*acc, 0, len(order))
	for _, id := range order {
		out = append(out, byID[id])
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		if out[i].bestRank != out[j].bestRank {
			return out[i].bestRank < out[j].bestRank
		}
		return out[i].hit.id < out[j].hit.id
	})
	hits := make([]Hit, len(out))
	for i, a := range out {
		hits[i] = a.hit
		hits[i].Score = a.score
	}
	return hits
}

// maxKeywordTerms caps the OR-query a single request can build.
const maxKeywordTerms = 32

// KeywordQuery turns a user's question into a websearch_to_tsquery string
// whose terms are OR-ed together.
//
// websearch_to_tsquery ANDs bare words, so a natural question ("how long does a
// customer have to ask for a refund") only matches a chunk containing every
// one of its words and the keyword channel returns nothing. Joining the terms
// with `or` lets ts_rank_cd do the work instead: chunks that match more terms,
// closer together, rank higher. Quoted phrases stay phrases. Leading `-`
// (websearch's negation) and stray quotes are dropped, because a question is
// not a search-engine query and "-" in front of a word is far more often a
// list dash than an exclusion. Stop words are removed by the text-search
// config, not here.
func KeywordQuery(text string) string {
	var terms []string
	add := func(t string) {
		if t != "" && len(terms) < maxKeywordTerms {
			terms = append(terms, t)
		}
	}
	rest := text
	for {
		open := strings.IndexByte(rest, '"')
		if open < 0 {
			break
		}
		close := strings.IndexByte(rest[open+1:], '"')
		if close < 0 {
			break
		}
		for _, w := range strings.Fields(rest[:open]) {
			add(cleanWord(w))
		}
		phrase := strings.ReplaceAll(strings.Join(cleanWords(rest[open+1:open+1+close]), " "), `"`, "")
		if phrase != "" {
			add(`"` + phrase + `"`)
		}
		rest = rest[open+1+close+1:]
	}
	for _, w := range strings.Fields(rest) {
		add(cleanWord(w))
	}
	return strings.Join(terms, " or ")
}

func cleanWords(s string) []string {
	var out []string
	for _, w := range strings.Fields(s) {
		if c := cleanWord(w); c != "" {
			out = append(out, c)
		}
	}
	return out
}

// cleanWord keeps letters, digits and inner hyphens (INV-2291, sign-ins) and
// drops the words websearch_to_tsquery treats as operators.
func cleanWord(w string) string {
	w = strings.TrimFunc(w, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	w = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' {
			return r
		}
		return ' '
	}, w)
	w = strings.Join(strings.Fields(w), " ")
	switch strings.ToLower(w) {
	case "or", "and", "not":
		return ""
	}
	if strings.Contains(w, " ") {
		// "don't" becomes "don t": keep it as one phrase so it can't become
		// two OR-ed terms with different weight.
		return `"` + w + `"`
	}
	return w
}

// Reranker reorders a candidate list with a more expensive signal. A real one
// is a cross-encoder or a hosted rerank model; none ships enabled, so the
// default path makes no network call.
type Reranker interface {
	Name() string
	Rerank(ctx context.Context, query string, hits []Hit) ([]Hit, error)
}

// OverlapReranker is an offline, deterministic reranker: it scores each
// candidate by the share of the query's distinct terms (three letters or
// more) that the chunk contains, and keeps the fused order as the tie-break.
// It exists to exercise the fourth column of the debugger without a model,
// and is labelled as such there. Enable with RERANKER=overlap.
type OverlapReranker struct{}

func (OverlapReranker) Name() string { return "overlap" }

func (OverlapReranker) Rerank(_ context.Context, query string, hits []Hit) ([]Hit, error) {
	terms := map[string]bool{}
	for _, t := range strings.FieldsFunc(strings.ToLower(query), notAlnum) {
		if len(t) >= 3 {
			terms[t] = true
		}
	}
	out := make([]Hit, len(hits))
	copy(out, hits)
	if len(terms) == 0 {
		return out, nil
	}
	for i := range out {
		words := map[string]bool{}
		for _, t := range strings.FieldsFunc(strings.ToLower(out[i].Text), notAlnum) {
			words[t] = true
		}
		n := 0
		for t := range terms {
			if words[t] {
				n++
			}
		}
		out[i].Score = float64(n) / float64(len(terms))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	return out, nil
}

func notAlnum(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }

// NewReranker maps a config value to a reranker. "" and "off" mean none.
func NewReranker(name string) (Reranker, error) {
	switch name {
	case "", "off":
		return nil, nil
	case "overlap":
		return OverlapReranker{}, nil
	}
	return nil, fmt.Errorf("unknown reranker %q (want off or overlap)", name)
}

// RankedHit is one row of a debugger column.
type RankedHit struct {
	Hit
	Rank int `json:"rank"`
}

// Debug is one query ranked every way at once, for the retrieval debugger.
type Debug struct {
	Query        string      `json:"query"`
	KeywordQuery string      `json:"keyword_query"`
	RRFK         int         `json:"rrf_k"`
	Vector       []RankedHit `json:"vector"`
	Keyword      []RankedHit `json:"keyword"`
	Fused        []RankedHit `json:"fused"`
	// Reranked is null when no reranker is configured (the default).
	Reranked []RankedHit `json:"reranked"`
	Reranker string      `json:"reranker"`
	// Space is the tenant's embedding space the vector column came from.
	Space string `json:"space"`
	// Degraded is true when the query could not be embedded: the vector
	// column is empty and fused is the keyword ranking alone.
	Degraded bool `json:"degraded"`
}

// Debug runs both channels once through the tenant + ACL filter and returns
// every list side by side, each truncated to the limit.
func (r *Repository) Debug(ctx context.Context, scope Scope, q Query) (Debug, error) {
	if scope.Tenant == "" {
		return Debug{}, ErrNoTenant
	}
	limit := clampLimit(q.Limit)
	n := max(limit, candidatesPerChannel)
	vec, space, err := r.vectorChannel(ctx, scope, q.Text, n)
	if err != nil && !errors.Is(err, ErrVectorUnavailable) {
		return Debug{}, err
	}
	degraded := err != nil
	kw, err := r.keyword(ctx, scope, q.Text, n)
	if err != nil {
		return Debug{}, err
	}
	fused := Fuse(r.rrfK, vec, kw)
	out := Debug{
		Query:        q.Text,
		KeywordQuery: KeywordQuery(q.Text),
		RRFK:         r.rrfK,
		Vector:       ranked(truncate(vec, limit)),
		Keyword:      ranked(truncate(kw, limit)),
		Fused:        ranked(truncate(fused, limit)),
		Reranker:     "off",
		Space:        space.Name,
		Degraded:     degraded,
	}
	if r.reranker != nil {
		re, err := r.reranker.Rerank(ctx, q.Text, truncate(fused, limit))
		if err != nil {
			return Debug{}, fmt.Errorf("rerank: %w", err)
		}
		out.Reranked = ranked(re)
		out.Reranker = r.reranker.Name()
	}
	return out, nil
}

func ranked(h []Hit) []RankedHit {
	out := make([]RankedHit, len(h))
	for i := range h {
		out[i] = RankedHit{Hit: h[i], Rank: i + 1}
	}
	return out
}
