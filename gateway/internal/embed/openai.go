package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/samanx10/conduit/gateway/internal/netguard"
)

// OpenAI talks to anything that speaks OpenAI's POST /v1/embeddings: the local
// embedder sidecar, OpenAI itself, and self-hosted TEI, vLLM, Ollama or LM
// Studio. One client for all of them is why the sidecar speaks this protocol.
type OpenAI struct {
	// BaseURL is the API root. "…/v1" gets "/embeddings" appended, anything
	// else "/v1/embeddings" (EmbeddingsURL), so both "http://embedder:8090" and
	// "https://api.openai.com/v1" work.
	BaseURL   string
	ModelName string
	APIKey    string // empty for the sidecar
	// Dimensions, when non-zero, is sent as `dimensions` (OpenAI's
	// text-embedding-3-* truncate to it). The sidecar rejects any value but
	// its native width, so the local space leaves it zero.
	Dimensions int
	// Timeout bounds one call. Zero means none beyond the context's.
	Timeout time.Duration
	HTTP    *http.Client
}

// EmbeddingsURL is the endpoint for an OpenAI-compatible base URL. The Python
// client (ingest/ingest/embed.py) uses the same rule.
func EmbeddingsURL(base string) string {
	base = strings.TrimRight(base, "/")
	if strings.HasSuffix(base, "/v1") {
		return base + "/embeddings"
	}
	return base + "/v1/embeddings"
}

// Model satisfies Embedder.
func (o OpenAI) Model() string { return o.ModelName }

func (o OpenAI) Dim() int { return Width }

// maxResponseBytes caps a provider's reply: 256 vectors of 768 floats as JSON
// is about 4 MB.
const maxResponseBytes = 16 << 20

func (o OpenAI) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	if o.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.Timeout)
		defer cancel()
	}
	body := map[string]any{"model": o.ModelName, "input": texts, "encoding_format": "float"}
	if o.Dimensions > 0 {
		body["dimensions"] = o.Dimensions
	}
	headers := map[string]string{}
	if o.APIKey != "" {
		headers["Authorization"] = "Bearer " + o.APIKey
	}
	var out struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := postJSON(ctx, o.HTTP, EmbeddingsURL(o.BaseURL), headers, body, &out); err != nil {
		return nil, err
	}
	if len(out.Data) != len(texts) {
		return nil, fmt.Errorf("provider returned %d vectors for %d inputs", len(out.Data), len(texts))
	}
	vecs := make([][]float32, len(texts))
	for _, d := range out.Data {
		if d.Index < 0 || d.Index >= len(texts) || vecs[d.Index] != nil {
			return nil, errors.New("provider returned an invalid response")
		}
		if len(d.Embedding) != Width {
			return nil, fmt.Errorf("provider returned %d dimensions, the space needs %d", len(d.Embedding), Width)
		}
		normalise(d.Embedding)
		vecs[d.Index] = d.Embedding
	}
	return vecs, nil
}

// ProviderError is a non-200 reply. It carries the status only: a provider's
// error body can echo the request (document text) and the key must never
// reach a log.
type ProviderError struct{ Status int }

func (e *ProviderError) Error() string { return fmt.Sprintf("provider returned %d", e.Status) }

// Rejected reports whether the provider refused the credentials, which no
// retry will fix (as opposed to a 429 or 5xx).
func Rejected(err error) bool {
	var pe *ProviderError
	return errors.As(err, &pe) && (pe.Status == http.StatusUnauthorized || pe.Status == http.StatusForbidden)
}

func postJSON(ctx context.Context, client *http.Client, url string, headers map[string]string, body, out any) error {
	if client == nil {
		client = defaultHTTP
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		switch {
		case errors.Is(err, netguard.ErrBlocked):
			return errors.New("provider address is on an internal network")
		case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
			return errors.New("provider timed out")
		}
		return errors.New("provider unreachable")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return errors.New("could not read the provider's response")
	}
	if resp.StatusCode != http.StatusOK {
		return &ProviderError{Status: resp.StatusCode}
	}
	// A fixed message: the decoder's error quotes the body's first bytes.
	if err := json.Unmarshal(raw, out); err != nil {
		return errors.New("provider returned an invalid response")
	}
	return nil
}
