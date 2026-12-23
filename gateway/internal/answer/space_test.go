package answer

import (
	"context"
	"testing"

	"github.com/samanx10/conduit/gateway/internal/retrieval"
)

// A searcher that reports its space, like retrieval.Repository.
type spaceSearch struct{ res retrieval.Result }

func (s spaceSearch) Search(context.Context, retrieval.Scope, retrieval.Query) ([]retrieval.Hit, error) {
	return s.res.Hits, nil
}

func (s spaceSearch) SearchInfo(context.Context, retrieval.Scope, retrieval.Query) (retrieval.Result, error) {
	return s.res, nil
}

// A paraphrase: no content term of the question is in the passage, so only
// the vector score can carry it.
var paraphrase = "What is the deadline to get my money back?"

func hitsAt(score float64) []retrieval.Hit {
	return []retrieval.Hit{{ChunkID: "c_1", DocumentID: "d", Title: "Billing policy", VectorScore: &score,
		Text: "A customer may request a refund within 30 days of the invoice date."}}
}

func TestTheGateIsTheSpaces(t *testing.T) {
	ctx := context.Background()
	scope := retrieval.Scope{Tenant: "acme"}

	// 0.5 clears hashing's 0.30 but not a space that measured 0.62.
	strict := spaceSearch{retrieval.Result{Hits: hitsAt(0.5), Space: "leaf-ir-768", MinScore: 0.62, MinCoverage: 0.9}}
	res, err := NewService(strict, nil, 0).Answer(ctx, scope, paraphrase)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Refused || res.RefusedBy != RefusedByGate || res.Space != "leaf-ir-768" {
		t.Fatalf("res = %+v", res)
	}
	ev := res.Evidence
	if ev == nil || ev.VectorScore == nil || *ev.VectorScore != 0.5 || ev.MinScore != 0.62 || ev.MinCoverage != 0.9 || ev.Coverage != 0 {
		t.Fatalf("evidence = %+v", ev)
	}

	lenient := spaceSearch{retrieval.Result{Hits: hitsAt(0.5), Space: "leaf-ir-768", MinScore: 0.45, MinCoverage: 0.9}}
	if res, _ := NewService(lenient, nil, 0).Answer(ctx, scope, paraphrase); res.Refused && res.RefusedBy == RefusedByGate {
		t.Fatalf("0.5 >= 0.45 must pass the gate: %+v", res)
	}

	// ANSWER_MIN_SCORE set by the operator wins over the space.
	if res, _ := NewService(lenient, nil, 0.7).Answer(ctx, scope, paraphrase); !res.Refused || res.Evidence.MinScore != 0.7 {
		t.Fatalf("override: %+v", res)
	}
	// A space with no numbers falls back to the defaults.
	bare := spaceSearch{retrieval.Result{Hits: hitsAt(0.31)}}
	if res, _ := NewService(bare, nil, 0).Answer(ctx, scope, paraphrase); res.Evidence.MinScore != DefaultMinScore || res.Evidence.MinCoverage != DefaultMinCoverage {
		t.Fatalf("defaults: %+v", res.Evidence)
	}
}

func TestDegradedAnswersRestOnCoverage(t *testing.T) {
	ctx := context.Background()
	scope := retrieval.Scope{Tenant: "acme"}
	keywordOnly := []retrieval.Hit{{ChunkID: "c_1", DocumentID: "d", Title: "Billing policy",
		Text: "A customer may request a refund within 30 days of the invoice date."}}
	s := spaceSearch{retrieval.Result{Hits: keywordOnly, Space: "leaf-ir-768", Degraded: true, MinScore: 0.6, MinCoverage: 0.5}}

	res, err := NewService(s, nil, 0).Answer(ctx, scope, "How long does a customer have to request a refund?")
	if err != nil || res.Refused || !res.Degraded || res.Evidence.VectorScore != nil || res.Evidence.Coverage < 0.5 {
		t.Fatalf("a covered question is still answered keyword-only: %+v %v", res, err)
	}
	res, err = NewService(s, nil, 0).Answer(ctx, scope, paraphrase)
	if err != nil || !res.Refused || res.RefusedBy != RefusedByGate || !res.Degraded {
		t.Fatalf("a paraphrase with no vectors is refused, not an error: %+v %v", res, err)
	}
}
