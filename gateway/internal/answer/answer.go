// Package answer turns retrieved chunks into a cited answer.
//
// One question is one retrieval and at most one model call. There is no loop,
// no tool use and no follow-up: Conduit is a gateway, and an agent harness
// that wants multi-step reasoning calls Conduit's tools instead.
//
// The model is behind AnswerModel. The default is an offline fake that
// composes an answer from the retrieved text itself, so tests, evals and a
// fresh install need no network and no key. A tenant that stores its own
// provider key (BYOK, keys.go) gets answers from that provider.
//
// Whether to answer at all is decided here, before any model is called (see
// Supported). That keeps the refusal behaviour identical across models and
// means an unanswerable question never costs a provider call.
package answer

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/samanx10/conduit/gateway/internal/retrieval"
)

// Refusal is the exact text returned when the documents don't support an
// answer. Provider prompts ask for the same sentence; isRefusal also catches
// it with typographic quotes or inside a longer reply.
const Refusal = "I can't answer that from the documents."

// Who refused, so the UI can say whether passages were sent to a model.
const (
	RefusedByGate  = "gate"  // the evidence gate: no model was called
	RefusedByModel = "model" // the model was called and declined or cited nothing
)

// Refusal reasons, for the API and the eval reports.
const (
	ReasonNoEvidence = "no_evidence"
	ReasonDeclined   = "model_declined"
	ReasonUncited    = "no_valid_citation"
)

// Passage is one numbered source handed to a model.
type Passage struct {
	N   int
	Hit retrieval.Hit
}

// AnswerModel writes an answer that cites passages as [n].
type AnswerModel interface {
	// Name is what the API reports as `model`: "fake", or the provider.
	Name() string
	Answer(ctx context.Context, question string, passages []Passage) (string, error)
}

type Citation struct {
	N          int     `json:"n"`
	ChunkID    string  `json:"chunk_id"`
	DocumentID string  `json:"document_id"`
	Title      string  `json:"title"`
	Section    *string `json:"section"`
	Page       *int    `json:"page"`
	Text       string  `json:"text"`
}

type Result struct {
	Answer    string     `json:"answer"`
	Citations []Citation `json:"citations"`
	Model     string     `json:"model"`
	Refused   bool       `json:"refused"`
	// RefusedBy is "gate" or "model" on a refusal, empty otherwise.
	RefusedBy string `json:"refused_by,omitempty"`
	Reason    string `json:"reason,omitempty"`
	// Space is the embedding space the passages were retrieved in.
	Space string `json:"space,omitempty"`
	// Degraded is true when the question could not be embedded and
	// retrieval ran keyword-only; the gate then rests on coverage alone.
	Degraded bool `json:"degraded,omitempty"`
	// Evidence is what the gate saw, so a refusal can be explained and the
	// gate calibrated (evals/retrieval/calibrate.py).
	Evidence *Evidence `json:"evidence,omitempty"`
}

// Evidence is the best of each gate signal over the retrieved passages and
// the thresholds they were held to.
type Evidence struct {
	// VectorScore is the highest cosine similarity among the passages the
	// vector channel returned; null when it returned none.
	VectorScore *float64 `json:"vector_score"`
	Coverage    float64  `json:"coverage"`
	MinScore    float64  `json:"min_score"`
	MinCoverage float64  `json:"min_coverage"`
}

func refusal(model, by, reason string) Result {
	return Result{Answer: Refusal, Citations: []Citation{}, Model: model, Refused: true, RefusedBy: by, Reason: reason}
}

// SpaceSearcher is a Searcher that also reports the tenant's embedding space
// and its gate (retrieval.Repository). Answer prefers it.
type SpaceSearcher interface {
	SearchInfo(ctx context.Context, scope retrieval.Scope, q retrieval.Query) (retrieval.Result, error)
}

// Searcher is the slice of the retrieval repository this package needs.
type Searcher interface {
	Search(ctx context.Context, scope retrieval.Scope, q retrieval.Query) ([]retrieval.Hit, error)
}

// ModelSource picks the model for a tenant: its BYOK provider, or nil for the
// default.
type ModelSource interface {
	ModelFor(ctx context.Context, tenant string) (AnswerModel, error)
}

type Service struct {
	search   Searcher
	models   ModelSource
	fallback AnswerModel
	// MinScore is the evidence threshold on cosine similarity, used when the
	// searcher reports no space (or, with OverrideMinScore, always).
	MinScore float64
	// OverrideMinScore makes MinScore win over the space's own threshold
	// (ANSWER_MIN_SCORE set by the operator).
	OverrideMinScore bool
	// MinCoverage is the share of the question's content terms one chunk must
	// contain to count as evidence on its own, when the space has none.
	MinCoverage float64
	// Passages is how many top chunks are handed to the model.
	Passages int
}

// The defaults are hashing-v1's, set from the 30-question eval (STATUS.md).
// With hashing-v1, cosine alone does not separate answerable from
// unanswerable questions (stop words inflate it, and a paraphrase scores near
// zero), so a chunk counts as evidence when either signal is strong. Every
// embedding space carries its own pair (embedding_spaces.min_evidence_score,
// min_coverage), measured by evals/retrieval/calibrate.py; these apply only
// when the searcher reports none.
const (
	DefaultMinScore    = 0.30
	DefaultMinCoverage = 0.5
)

// NewService builds the answer path. minScore > 0 (ANSWER_MIN_SCORE) overrides
// every space's own threshold; 0 uses the space's.
func NewService(s Searcher, models ModelSource, minScore float64) *Service {
	svc := &Service{
		search: s, models: models, fallback: Fake{},
		MinScore: DefaultMinScore, MinCoverage: DefaultMinCoverage, Passages: 4,
	}
	if minScore > 0 {
		svc.MinScore, svc.OverrideMinScore = minScore, true
	}
	return svc
}

// retrieve searches and returns the gate thresholds that apply.
func (s *Service) retrieve(ctx context.Context, scope retrieval.Scope, question string) (retrieval.Result, error) {
	q := retrieval.Query{Text: question, Limit: s.Passages}
	if ss, ok := s.search.(SpaceSearcher); ok {
		res, err := ss.SearchInfo(ctx, scope, q)
		if err != nil {
			return retrieval.Result{}, err
		}
		if res.MinScore <= 0 || s.OverrideMinScore {
			res.MinScore = s.MinScore
		}
		if res.MinCoverage <= 0 {
			res.MinCoverage = s.MinCoverage
		}
		return res, nil
	}
	hits, err := s.search.Search(ctx, scope, q)
	if err != nil {
		return retrieval.Result{}, err
	}
	return retrieval.Result{Hits: hits, MinScore: s.MinScore, MinCoverage: s.MinCoverage}, nil
}

var ErrModel = errors.New("answer model failed")

func (s *Service) Answer(ctx context.Context, scope retrieval.Scope, question string) (Result, error) {
	found, err := s.retrieve(ctx, scope, question)
	if err != nil {
		return Result{}, err
	}
	res, err := s.answer(ctx, scope, question, found)
	if err != nil {
		return Result{}, err
	}
	res.Space, res.Degraded = found.Space, found.Degraded
	ev := Measure(question, found.Hits)
	ev.MinScore, ev.MinCoverage = found.MinScore, found.MinCoverage
	res.Evidence = &ev
	return res, nil
}

func (s *Service) answer(ctx context.Context, scope retrieval.Scope, question string, found retrieval.Result) (Result, error) {
	hits := found.Hits
	model := s.fallback
	if s.models != nil {
		m, err := s.models.ModelFor(ctx, scope.Tenant)
		if err != nil {
			return Result{}, err
		}
		if m != nil {
			model = m
		}
	}

	if !Supported(question, hits, found.MinScore, found.MinCoverage) {
		return refusal(model.Name(), RefusedByGate, ReasonNoEvidence), nil
	}

	passages := make([]Passage, len(hits))
	for i, h := range hits {
		passages[i] = Passage{N: i + 1, Hit: h}
	}
	text, err := model.Answer(ctx, question, passages)
	if err != nil {
		return Result{}, fmt.Errorf("%w: %s: %w", ErrModel, model.Name(), err)
	}
	text = strings.TrimSpace(text)
	if text == "" || isRefusal(text) {
		return refusal(model.Name(), RefusedByModel, ReasonDeclined), nil
	}
	// An answer that cites no passage it was given is not grounded, whatever
	// it says. Its text stays out of the response: it may be outside knowledge
	// or a paraphrased refusal, and either way the UI would show it as cited.
	cited := Cited(text, passages)
	if len(cited) == 0 {
		return refusal(model.Name(), RefusedByModel, ReasonUncited), nil
	}
	return Result{Answer: text, Citations: cited, Model: model.Name()}, nil
}

var refusalKey = normalise(strings.TrimSuffix(Refusal, "."))

// isRefusal finds the refusal sentence anywhere in the reply, ignoring case
// and curly apostrophes ("I can’t answer that from the documents").
func isRefusal(text string) bool {
	return strings.Contains(normalise(text), refusalKey)
}

func normalise(s string) string {
	s = strings.NewReplacer("\u2019", "'", "\u2018", "'", "\u02bc", "'", "`", "'").Replace(s)
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// Supported reports whether the retrieved chunks are evidence enough to
// answer from: some chunk's vector similarity reaches minScore, or some chunk
// contains at least minCoverage of the question's content terms.
func Supported(question string, hits []retrieval.Hit, minScore, minCoverage float64) bool {
	terms := contentTerms(question)
	for _, h := range hits {
		if h.VectorScore != nil && *h.VectorScore >= minScore {
			return true
		}
		if len(terms) > 0 && Coverage(terms, h.Text) >= minCoverage {
			return true
		}
	}
	return false
}

// Measure returns the best vector score and the best coverage over hits.
func Measure(question string, hits []retrieval.Hit) Evidence {
	var ev Evidence
	terms := contentTerms(question)
	for _, h := range hits {
		if h.VectorScore != nil && (ev.VectorScore == nil || *h.VectorScore > *ev.VectorScore) {
			v := *h.VectorScore
			ev.VectorScore = &v
		}
		if len(terms) > 0 {
			ev.Coverage = max(ev.Coverage, Coverage(terms, h.Text))
		}
	}
	return ev
}

// Coverage is the share of terms that occur in text, after the same crude
// normalisation on both sides.
func Coverage(terms map[string]bool, text string) float64 {
	if len(terms) == 0 {
		return 0
	}
	have := contentTerms(text)
	n := 0
	for t := range terms {
		if have[t] {
			n++
		}
	}
	return float64(n) / float64(len(terms))
}

// marker matches [1], a list [1, 2] and a range [1-3] (hyphen or en dash).
var marker = regexp.MustCompile(`\[(\d{1,2}(?:\s*[,\x{2013}-]\s*\d{1,2})*)\]`)

// markerNumbers expands one marker's inside ("1, 3-4") into passage
// numbers. A range is capped at max so "[1-99]" can't cite more passages
// than were given; a backwards range counts as nothing.
func markerNumbers(inner string, max int) []int {
	var out []int
	for _, part := range strings.Split(inner, ",") {
		part = strings.TrimSpace(part)
		lo, hi, isRange := strings.Cut(strings.ReplaceAll(part, "\u2013", "-"), "-")
		a, _ := strconv.Atoi(strings.TrimSpace(lo))
		if !isRange {
			out = append(out, a)
			continue
		}
		b, _ := strconv.Atoi(strings.TrimSpace(hi))
		for n := a; n <= min(b, max); n++ {
			out = append(out, n)
		}
	}
	return out
}

// Cited returns the passages the answer actually cites, in order of n. A
// marker that points at no passage is ignored rather than invented into a
// citation.
func Cited(text string, passages []Passage) []Citation {
	seen := map[int]bool{}
	for _, m := range marker.FindAllStringSubmatch(text, -1) {
		for _, n := range markerNumbers(m[1], len(passages)) {
			seen[n] = true
		}
	}
	out := []Citation{}
	for _, p := range passages {
		if !seen[p.N] {
			continue
		}
		out = append(out, Citation{
			N: p.N, ChunkID: p.Hit.ChunkID, DocumentID: p.Hit.DocumentID, Title: p.Hit.Title,
			Section: p.Hit.Section, Page: p.Hit.Page, Text: p.Hit.Text,
		})
	}
	return out
}

// Fake is the offline default model. It is deterministic and extractive: it
// takes the best-matching sentence of each top passage (the one sharing the
// most content terms with the question), keeps only the sentences that tie
// for the best overlap (at most two), and quotes them with their citation
// numbers in passage order. It does not paraphrase, reason or combine facts,
// and the UI labels it as a fake.
type Fake struct{}

func (Fake) Name() string { return "fake" }

func (Fake) Answer(_ context.Context, question string, passages []Passage) (string, error) {
	terms := contentTerms(question)
	type pick struct {
		sentence string
		overlap  int
		n        int
	}
	var picks []pick
	best := 0
	for _, p := range passages {
		sentence, overlap := bestSentence(p.Hit.Text, terms)
		if sentence == "" {
			continue
		}
		picks = append(picks, pick{sentence, overlap, p.N})
		best = max(best, overlap)
	}
	if best == 0 {
		return Refusal, nil
	}
	var parts []string
	for _, p := range picks {
		if p.overlap == best && len(parts) < 2 {
			parts = append(parts, fmt.Sprintf("%s [%d]", p.sentence, p.n))
		}
	}
	return strings.Join(parts, " "), nil
}

var stop = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`the and for what how does are can with when who whom which
		should after have has had from that this there our into about many long much you your any
		did get they them their its was were will would could been being not but all also may
		than then out who why where some such only own same too very just over under again
		happen happens need needs want`) {
		stop[w] = true
	}
}

// contentTerms lowercases, drops short words and stop words, and strips a
// plural or tense suffix so "laptops" meets "laptop" and "approves" meets
// "approved". Deliberately crude: it only has to work for the coverage test.
func contentTerms(text string) map[string]bool {
	out := map[string]bool{}
	for _, t := range strings.FieldsFunc(strings.ToLower(text), notAlnum) {
		if len(t) < 3 || stop[t] {
			continue
		}
		out[stem(t)] = true
	}
	return out
}

func stem(t string) string {
	for _, suf := range []string{"ing", "ed", "es", "s"} {
		if strings.HasSuffix(t, suf) && len(t)-len(suf) >= 3 {
			return t[:len(t)-len(suf)]
		}
	}
	return t
}

func notAlnum(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }

// bestSentence returns the sentence of text with the most question terms,
// earliest first on a tie. Markdown heading lines are skipped: they are labels,
// not answers.
func bestSentence(text string, terms map[string]bool) (string, int) {
	type cand struct {
		s     string
		score int
		pos   int
	}
	var cands []cand
	for _, s := range sentences(text) {
		if len(s) < 12 {
			continue // a list number ("1.") or a stray fragment
		}
		n := 0
		for t := range contentTerms(s) {
			if terms[t] {
				n++
			}
		}
		cands = append(cands, cand{s, n, len(cands)})
	}
	if len(cands) == 0 {
		return "", 0
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].score > cands[j].score })
	return cands[0].s, cands[0].score
}

func sentences(text string) []string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			lines = append(lines, "\n")
			continue
		}
		lines = append(lines, line)
	}
	var out []string
	for _, para := range strings.Split(strings.Join(lines, " "), "\n") {
		para = strings.Join(strings.Fields(para), " ")
		for para != "" {
			i := strings.Index(para, ". ")
			if i < 0 {
				out = append(out, para)
				break
			}
			out = append(out, para[:i+1])
			para = strings.TrimSpace(para[i+2:])
		}
	}
	return out
}
