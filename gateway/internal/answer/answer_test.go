package answer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/samanx10/conduit/gateway/internal/retrieval"
)

func score(v float64) *float64 { return &v }

type stubSearch struct {
	hits  []retrieval.Hit
	scope retrieval.Scope
	query retrieval.Query
}

func (s *stubSearch) Search(_ context.Context, scope retrieval.Scope, q retrieval.Query) ([]retrieval.Hit, error) {
	s.scope, s.query = scope, q
	return s.hits, nil
}

type stubModels struct{ m AnswerModel }

func (s stubModels) ModelFor(context.Context, string) (AnswerModel, error) { return s.m, nil }

type countingModel struct {
	calls int
	reply string
	err   error
}

func (c *countingModel) Name() string { return "anthropic" }
func (c *countingModel) Answer(context.Context, string, []Passage) (string, error) {
	c.calls++
	return c.reply, c.err
}

var refundHits = []retrieval.Hit{
	{ChunkID: "c_11", DocumentID: "d1", Title: "Billing policy", VectorScore: score(0.62),
		Text: "## Refunds\n\nA customer may request a refund within 30 days of the invoice date. Refunds above 500 USD need a second approver."},
	{ChunkID: "c_12", DocumentID: "d1", Title: "Billing policy", VectorScore: score(0.41),
		Text: "## Failed payments\n\nWhen a charge fails, the account enters a grace period of 14 days."},
	{ChunkID: "c_30", DocumentID: "d2", Title: "Runbook vpn", Text: "Check the client version."},
}

func TestFakeAnswerCitesTopChunks(t *testing.T) {
	search := &stubSearch{hits: refundHits}
	svc := NewService(search, nil, 0.3)
	res, err := svc.Answer(context.Background(), retrieval.Scope{Tenant: "acme", Groups: []string{"hr"}}, "How long does a customer have to request a refund?")
	if err != nil {
		t.Fatal(err)
	}
	if res.Refused || res.Model != "fake" {
		t.Fatalf("unexpected result %+v", res)
	}
	if !strings.HasPrefix(res.Answer, "A customer may request a refund within 30 days of the invoice date. [1]") {
		t.Fatalf("answer %q", res.Answer)
	}
	if len(res.Citations) == 0 || res.Citations[0].N != 1 || res.Citations[0].ChunkID != "c_11" || res.Citations[0].Title != "Billing policy" {
		t.Fatalf("citations %+v", res.Citations)
	}
	for _, c := range res.Citations {
		if !strings.Contains(res.Answer, "["+string(rune('0'+c.N))+"]") {
			t.Fatalf("citation %d is not in the answer", c.N)
		}
	}
	// The scope passes through untouched: the service never widens it.
	if search.scope.Tenant != "acme" || len(search.scope.Groups) != 1 {
		t.Fatalf("scope changed: %+v", search.scope)
	}
	// Deterministic.
	again, _ := svc.Answer(context.Background(), retrieval.Scope{Tenant: "acme"}, "How long does a customer have to request a refund?")
	if again.Answer != res.Answer {
		t.Fatal("the fake must be deterministic")
	}
}

func TestRefusal(t *testing.T) {
	cases := []struct {
		name string
		hits []retrieval.Hit
	}{
		{"no hits", nil},
		{"weak hits", []retrieval.Hit{{ChunkID: "c_1", Text: "Something unrelated entirely.", VectorScore: score(0.12)}}},
		{"keyword-only hits", []retrieval.Hit{{ChunkID: "c_1", Text: "Some text here."}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			model := &countingModel{reply: "should not be called"}
			svc := NewService(&stubSearch{hits: tc.hits}, stubModels{model}, 0.3)
			res, err := svc.Answer(context.Background(), retrieval.Scope{Tenant: "acme"}, "What is the parental leave policy in Germany?")
			if err != nil {
				t.Fatal(err)
			}
			if !res.Refused || res.Answer != Refusal || len(res.Citations) != 0 {
				t.Fatalf("want a refusal, got %+v", res)
			}
			if model.calls != 0 {
				t.Fatal("an unsupported question must not cost a provider call")
			}
			if res.Model != "anthropic" {
				t.Fatalf("model %q", res.Model)
			}
		})
	}
}

func TestProviderModelIsCalledOnce(t *testing.T) {
	model := &countingModel{reply: "Refunds within 30 days [1], grace period 14 days [2]. Also [9]."}
	svc := NewService(&stubSearch{hits: refundHits}, stubModels{model}, 0.3)
	res, err := svc.Answer(context.Background(), retrieval.Scope{Tenant: "acme"}, "refund and grace period?")
	if err != nil {
		t.Fatal(err)
	}
	if model.calls != 1 {
		t.Fatalf("calls %d, want exactly 1", model.calls)
	}
	if len(res.Citations) != 2 || res.Citations[0].ChunkID != "c_11" || res.Citations[1].ChunkID != "c_12" {
		t.Fatalf("an out-of-range [9] must be dropped, got %+v", res.Citations)
	}
}

func TestProviderRefusalAndError(t *testing.T) {
	model := &countingModel{reply: Refusal}
	res, err := NewService(&stubSearch{hits: refundHits}, stubModels{model}, 0.3).Answer(context.Background(), retrieval.Scope{Tenant: "acme"}, "q")
	if err != nil || !res.Refused {
		t.Fatalf("a model refusal is a refusal: %+v %v", res, err)
	}
	model = &countingModel{err: errors.New("provider returned 401")}
	_, err = NewService(&stubSearch{hits: refundHits}, stubModels{model}, 0.3).Answer(context.Background(), retrieval.Scope{Tenant: "acme"}, "q")
	if !errors.Is(err, ErrModel) {
		t.Fatalf("want ErrModel, got %v", err)
	}
}

func TestCited(t *testing.T) {
	ps := []Passage{{N: 1, Hit: refundHits[0]}, {N: 2, Hit: refundHits[1]}, {N: 3, Hit: refundHits[2]}}
	cases := map[string][]string{
		"no markers":         {},
		"one [2]":            {"c_12"},
		"[3] then [1][1]":    {"c_11", "c_30"},
		"[0] and [4] [x]":    {},
		"nested [[2]] works": {"c_12"},
	}
	for text, want := range cases {
		got := Cited(text, ps)
		if len(got) != len(want) {
			t.Fatalf("%q: got %d citations, want %d", text, len(got), len(want))
		}
		for i := range want {
			if got[i].ChunkID != want[i] {
				t.Fatalf("%q: got %s, want %s", text, got[i].ChunkID, want[i])
			}
		}
	}
}

func passages() []Passage {
	return []Passage{{N: 1, Hit: refundHits[0]}}
}

func TestAnthropicClient(t *testing.T) {
	var got struct {
		Model    string `json:"model"`
		System   string `json:"system"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Method != http.MethodPost {
			t.Errorf("path %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("x-api-key") != "sk-test-key" || r.Header.Get("anthropic-version") == "" {
			t.Errorf("headers %v", r.Header)
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"Within 30 days [1]."}]}`))
	}))
	defer srv.Close()

	out, err := Anthropic{BaseURL: srv.URL, Model: DefaultAnthropicModel, APIKey: "sk-test-key", HTTP: srv.Client()}.
		Answer(context.Background(), "refund window?", passages())
	if err != nil || out != "Within 30 days [1]." {
		t.Fatalf("got %q %v", out, err)
	}
	if got.Model != "claude-sonnet-5-5" || !strings.Contains(got.System, Refusal) || len(got.Messages) != 1 ||
		!strings.Contains(got.Messages[0].Content, "[1] Billing policy") || !strings.Contains(got.Messages[0].Content, "Question: refund window?") {
		t.Fatalf("request %+v", got)
	}
}

func TestOpenAIClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer sk-openai-test" {
			t.Errorf("request %s %v", r.URL.Path, r.Header)
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"30 days [1]."}}]}`))
	}))
	defer srv.Close()
	out, err := OpenAI{BaseURL: srv.URL + "/v1/", Model: "m", APIKey: "sk-openai-test", HTTP: srv.Client()}.
		Answer(context.Background(), "q", passages())
	if err != nil || out != "30 days [1]." {
		t.Fatalf("got %q %v", out, err)
	}
}

func TestGeminiClient(t *testing.T) {
	var got struct {
		SystemInstruction struct {
			Parts []struct{ Text string } `json:"parts"`
		} `json:"systemInstruction"`
		Contents []struct {
			Role  string                  `json:"role"`
			Parts []struct{ Text string } `json:"parts"`
		} `json:"contents"`
		GenerationConfig struct {
			MaxOutputTokens int `json:"maxOutputTokens"`
		} `json:"generationConfig"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1beta/models/gemini-3.5-flash:generateContent" {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		// The key travels in a header, never in the URL.
		if r.Header.Get("x-goog-api-key") != "AIza-test-key" || r.URL.RawQuery != "" {
			t.Errorf("auth: header %q query %q", r.Header.Get("x-goog-api-key"), r.URL.RawQuery)
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[` +
			`{"text":"Let me think about the refund.","thought":true},` +
			`{"text":"Within 30 days "},{"text":"[1]."}]}}]}`))
	}))
	defer srv.Close()

	out, err := Gemini{BaseURL: srv.URL + "/", Model: DefaultGeminiModel, APIKey: "AIza-test-key", HTTP: srv.Client()}.
		Answer(context.Background(), "refund window?", passages())
	if err != nil || out != "Within 30 days [1]." {
		t.Fatalf("got %q %v", out, err)
	}
	if len(got.SystemInstruction.Parts) != 1 || !strings.Contains(got.SystemInstruction.Parts[0].Text, Refusal) ||
		len(got.Contents) != 1 || got.Contents[0].Role != "user" ||
		!strings.Contains(got.Contents[0].Parts[0].Text, "Question: refund window?") ||
		got.GenerationConfig.MaxOutputTokens != maxAnswerTokens {
		t.Fatalf("request %+v", got)
	}

	for name, body := range map[string]string{
		"blocked prompt, no candidates": `{"promptFeedback":{"blockReason":"SAFETY"}}`,
		"thoughts only":                 `{"candidates":[{"content":{"parts":[{"text":"hmm","thought":true}]}}]}`,
	} {
		empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(body))
		}))
		if _, err := (Gemini{BaseURL: empty.URL, Model: "m", APIKey: "k", HTTP: empty.Client()}).
			Answer(context.Background(), "q", passages()); err == nil {
			t.Errorf("%s: want an error", name)
		}
		empty.Close()
	}
}

func TestProviderErrorsDoNotLeakTheKey(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"401 echoing the key", 401, `{"error":"invalid key sk-secret-key"}`},
		{"200 with no content", 200, `{"content":[]}`},
		{"200 not json", 200, `<html>`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			for _, m := range []AnswerModel{
				Anthropic{BaseURL: srv.URL, Model: "m", APIKey: "sk-secret-key", HTTP: srv.Client()},
				OpenAI{BaseURL: srv.URL, Model: "m", APIKey: "sk-secret-key", HTTP: srv.Client()},
				Gemini{BaseURL: srv.URL, Model: "m", APIKey: "sk-secret-key", HTTP: srv.Client()},
			} {
				_, err := m.Answer(context.Background(), "q", passages())
				if err == nil {
					t.Fatalf("%s: want an error", m.Name())
				}
				if strings.Contains(err.Error(), "sk-secret-key") {
					t.Fatalf("%s: error leaks the key: %v", m.Name(), err)
				}
			}
		})
	}
}

func TestSupported(t *testing.T) {
	refund := []retrieval.Hit{{Text: "A customer may request a refund within 30 days.", VectorScore: score(0.1)}}
	cases := []struct {
		name     string
		question string
		hits     []retrieval.Hit
		want     bool
	}{
		{"strong vector score", "anything", []retrieval.Hit{{Text: "x", VectorScore: score(0.31)}}, true},
		{"term coverage with a weak vector", "How long does a customer have to ask for a refund?", refund, true},
		{"plural meets singular", "How do I replace laptops?", []retrieval.Hit{{Text: "Every laptop is replaced."}}, true},
		{"one shared word is not enough", "What is the parental leave policy in Germany?", []retrieval.Hit{{Text: "# Laptop and device policy", VectorScore: score(0.25)}}, false},
		{"stop words only", "what is the", refund, false},
		{"no hits", "refund", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Supported(tc.question, tc.hits, DefaultMinScore, DefaultMinCoverage); got != tc.want {
				t.Fatalf("Supported = %v, want %v", got, tc.want)
			}
		})
	}
}
