package embed

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// DefaultGeminiBaseURL is Google AI Studio's API (an AI Studio key).
const DefaultGeminiBaseURL = "https://generativelanguage.googleapis.com"

// Gemini task types: queries and documents are embedded differently.
const (
	GeminiQuery    = "RETRIEVAL_QUERY"
	GeminiDocument = "RETRIEVAL_DOCUMENT"
)

// GeminiModelName is what a model name may look like: it becomes a path
// segment of the request URL.
var GeminiModelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Gemini calls models/{model}:batchEmbedContents with outputDimensionality
// 768. Below 3072 dimensions Gemini's vectors are not unit length, so every
// one is normalised here.
type Gemini struct {
	BaseURL   string
	ModelName string
	APIKey    string
	TaskType  string // GeminiQuery or GeminiDocument
	Timeout   time.Duration
	HTTP      *http.Client
}

func (g Gemini) Model() string { return g.ModelName }
func (g Gemini) Dim() int      { return Width }

// Gemini takes at most 100 requests per batch call.
const geminiMaxBatch = 100

func (g Gemini) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	if !GeminiModelName.MatchString(g.ModelName) {
		return nil, fmt.Errorf("invalid gemini model name")
	}
	if g.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, g.Timeout)
		defer cancel()
	}
	base := g.BaseURL
	if base == "" {
		base = DefaultGeminiBaseURL
	}
	endpoint := strings.TrimRight(base, "/") + "/v1beta/models/" + url.PathEscape(g.ModelName) + ":batchEmbedContents"
	task := g.TaskType
	if task == "" {
		task = GeminiQuery
	}
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += geminiMaxBatch {
		batch := texts[start:min(start+geminiMaxBatch, len(texts))]
		reqs := make([]map[string]any, len(batch))
		for i, t := range batch {
			reqs[i] = map[string]any{
				"model":                "models/" + g.ModelName,
				"content":              map[string]any{"parts": []map[string]string{{"text": t}}},
				"taskType":             task,
				"outputDimensionality": Width,
			}
		}
		var resp struct {
			Embeddings []struct {
				Values []float32 `json:"values"`
			} `json:"embeddings"`
		}
		if err := postJSON(ctx, g.HTTP, endpoint, map[string]string{"x-goog-api-key": g.APIKey},
			map[string]any{"requests": reqs}, &resp); err != nil {
			return nil, err
		}
		if len(resp.Embeddings) != len(batch) {
			return nil, fmt.Errorf("provider returned %d vectors for %d inputs", len(resp.Embeddings), len(batch))
		}
		for _, e := range resp.Embeddings {
			if len(e.Values) != Width {
				return nil, fmt.Errorf("provider returned %d dimensions, the space needs %d", len(e.Values), Width)
			}
			normalise(e.Values)
			out = append(out, e.Values)
		}
	}
	return out, nil
}
