package retrieval

import (
	"context"
	"math"
	"testing"
)

func hits(ids ...string) []Hit {
	out := make([]Hit, len(ids))
	for i, id := range ids {
		out[i] = Hit{ChunkID: id}
	}
	return out
}

func ids(h []Hit) []string {
	out := make([]string, len(h))
	for i := range h {
		out[i] = h[i].ChunkID
	}
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestFuse(t *testing.T) {
	cases := []struct {
		name  string
		k     int
		lists [][]Hit
		want  []string
	}{
		{
			name:  "agreement beats a single first place",
			k:     60,
			lists: [][]Hit{hits("a", "b", "c"), hits("b", "c", "a")},
			want:  []string{"b", "a", "c"},
		},
		{
			name:  "a chunk in only one list still appears",
			k:     60,
			lists: [][]Hit{hits("a", "b"), hits("c")},
			want:  []string{"a", "c", "b"},
		},
		{
			name:  "one empty channel keeps the other's order",
			k:     60,
			lists: [][]Hit{hits("x", "y", "z"), nil},
			want:  []string{"x", "y", "z"},
		},
		{
			name:  "both empty",
			k:     60,
			lists: [][]Hit{nil, nil},
			want:  []string{},
		},
		{
			name:  "k <= 0 falls back to the default",
			k:     0,
			lists: [][]Hit{hits("a", "b"), hits("b", "a")},
			want:  []string{"a", "b"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ids(Fuse(tc.k, tc.lists...))
			if !equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFuseScoresAreRRF(t *testing.T) {
	got := Fuse(60, hits("a", "b"), hits("b"))
	// b: 1/(60+2) + 1/(60+1); a: 1/(60+1)
	wantB := 1.0/62 + 1.0/61
	if got[0].ChunkID != "b" || math.Abs(got[0].Score-wantB) > 1e-12 {
		t.Fatalf("b scored %v, want %v", got[0].Score, wantB)
	}
	if math.Abs(got[1].Score-1.0/61) > 1e-12 {
		t.Fatalf("a scored %v", got[1].Score)
	}
}

func TestFuseKeepsVectorScore(t *testing.T) {
	s := 0.42
	vec := []Hit{{ChunkID: "a", VectorScore: &s}}
	kw := []Hit{{ChunkID: "a"}, {ChunkID: "b"}}
	got := Fuse(60, kw, vec)
	if got[0].VectorScore == nil || *got[0].VectorScore != 0.42 {
		t.Fatalf("vector score lost: %+v", got[0])
	}
	if got[1].VectorScore != nil {
		t.Fatal("a keyword-only hit must not get a vector score")
	}
}

func TestKeywordQuery(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"refund policy", "refund or policy"},
		{"How long does a customer have to ask for a refund?", "How or long or does or a or customer or have or to or ask or for or a or refund"},
		{`"grace period" for failed payments`, `"grace period" or for or failed or payments`},
		{"-refund", "refund"},
		{"INV-2291 status", "INV-2291 or status"},
		{"sign-ins lock", "sign-ins or lock"},
		{"cats OR dogs AND not birds", "cats or dogs or birds"},
		{"don't reset", `"don t" or reset`},
		{`unbalanced "quote here`, "unbalanced or quote or here"},
		{`"" empty phrase`, "empty or phrase"},
		{"!!! ??? ...", ""},
		{"", ""},
		{`'; DROP TABLE chunks; --`, "DROP or TABLE or chunks"},
	}
	for _, tc := range cases {
		if got := KeywordQuery(tc.in); got != tc.want {
			t.Errorf("KeywordQuery(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestKeywordQueryCapsTerms(t *testing.T) {
	in := ""
	for i := 0; i < 100; i++ {
		in += "word "
	}
	got := KeywordQuery(in)
	n := 1
	for i := 0; i+4 <= len(got); i++ {
		if got[i:i+4] == " or " {
			n++
		}
	}
	if n != maxKeywordTerms {
		t.Fatalf("got %d terms, want %d", n, maxKeywordTerms)
	}
}

func TestParseMode(t *testing.T) {
	for in, want := range map[string]Mode{"": ModeHybrid, "hybrid": ModeHybrid, "vector": ModeVector, "keyword": ModeKeyword} {
		got, err := ParseMode(in)
		if err != nil || got != want {
			t.Errorf("ParseMode(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := ParseMode("bm25"); err == nil {
		t.Error("unknown mode accepted")
	}
}

func TestOverlapReranker(t *testing.T) {
	in := []Hit{
		{ChunkID: "a", Text: "nothing relevant here"},
		{ChunkID: "b", Text: "the VPN client version must be 6.2"},
		{ChunkID: "c", Text: "VPN only"},
	}
	got, err := OverlapReranker{}.Rerank(context.Background(), "vpn client version", in)
	if err != nil {
		t.Fatal(err)
	}
	if !equal(ids(got), []string{"b", "c", "a"}) {
		t.Fatalf("got %v", ids(got))
	}
	if in[0].ChunkID != "a" {
		t.Fatal("rerank must not reorder its input in place")
	}
}

func TestNewReranker(t *testing.T) {
	if r, err := NewReranker("off"); r != nil || err != nil {
		t.Fatal("off must mean no reranker")
	}
	if r, err := NewReranker(""); r != nil || err != nil {
		t.Fatal("empty must mean no reranker")
	}
	if _, err := NewReranker("cohere"); err == nil {
		t.Fatal("unknown reranker accepted")
	}
}
