package embed

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/samanx10/conduit/gateway/internal/secrets"
)

// Keys holds each workspace's own embeddings provider (BYOK), sealed like the
// answer-model key (internal/answer/keys.go) but bound to "embedding:<tenant>",
// so neither key opens in the other's table. The plaintext key leaves this
// type only inside a provider client.
type Keys struct {
	pool *pgxpool.Pool
	box  *secrets.Box
	// AllowInternal (CONDUIT_DEV=1) permits http base URLs and lifts the
	// internal-address guard, for a provider on the laptop.
	AllowInternal bool
	Timeout       time.Duration
	GeminiBaseURL string
	http          *http.Client
}

func NewKeys(pool *pgxpool.Pool, box *secrets.Box, allowInternal bool, timeout time.Duration) *Keys {
	return &Keys{pool: pool, box: box, AllowInternal: allowInternal, Timeout: timeout,
		GeminiBaseURL: DefaultGeminiBaseURL, http: GuardedHTTP(allowInternal)}
}

// Enabled is false when the gateway has no CONDUIT_SECRETS_KEY to seal with.
func (k *Keys) Enabled() bool { return k != nil && k.box != nil }

// DefaultOpenAIBaseURL and the default models, for a key saved without them.
const (
	DefaultOpenAIBaseURL = "https://api.openai.com/v1"
	DefaultOpenAIModel   = "text-embedding-3-small"
	DefaultGeminiModel   = "gemini-embedding-001"
)

type KeyInfo struct {
	Configured     bool       `json:"configured"`
	Provider       string     `json:"provider,omitempty"`
	Model          string     `json:"model,omitempty"`
	BaseURL        *string    `json:"base_url,omitempty"`
	SendDimensions bool       `json:"send_dimensions"`
	Last4          string     `json:"last4,omitempty"`
	UpdatedAt      *time.Time `json:"updated_at,omitempty"`
}

type KeyInput struct {
	Provider string `json:"provider"`
	APIKey   string `json:"api_key"`
	Model    string `json:"model"`
	BaseURL  string `json:"base_url"`
	// SendDimensions defaults to true (OpenAI's text-embedding-3-*).
	SendDimensions *bool `json:"send_dimensions"`
}

// ErrInvalid is a caller error in a settings change, with a reason fit to show.
type ErrInvalid struct{ Reason string }

func (e ErrInvalid) Error() string { return e.Reason }

func keyAAD(tenant string) []byte { return []byte("embedding:" + tenant) }

// ProviderSpace is the space a BYOK provider's vectors live in.
func ProviderSpace(provider string) (int16, bool) {
	switch provider {
	case ProviderOpenAI:
		return SpaceOpenAI, true
	case ProviderGemini:
		return SpaceGemini, true
	}
	return 0, false
}

// Get returns what the API may show about the tenant's key: never the key.
func (k *Keys) Get(ctx context.Context, q Querier, tenant string) (KeyInfo, error) {
	var info KeyInfo
	var updated time.Time
	err := q.QueryRow(ctx, `
		SELECT provider, model, base_url, send_dimensions, key_last4, updated_at
		FROM tenant_embedding_keys WHERE tenant_id = $1`, tenant,
	).Scan(&info.Provider, &info.Model, &info.BaseURL, &info.SendDimensions, &info.Last4, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return KeyInfo{}, nil
	}
	if err != nil {
		return KeyInfo{}, fmt.Errorf("read embeddings key: %w", err)
	}
	info.Configured, info.UpdatedAt = true, &updated
	return info, nil
}

// normalise validates in and fills its defaults.
func (k *Keys) normalise(in KeyInput) (KeyInput, error) {
	in.APIKey = strings.TrimSpace(in.APIKey)
	in.Model = strings.TrimSpace(in.Model)
	in.BaseURL = strings.TrimSpace(in.BaseURL)
	if len(in.APIKey) < 8 || len(in.APIKey) > 512 {
		return in, ErrInvalid{"api_key must be 8 to 512 characters"}
	}
	switch in.Provider {
	case ProviderOpenAI:
		if in.Model == "" {
			in.Model = DefaultOpenAIModel
		}
		if in.BaseURL == "" {
			in.BaseURL = DefaultOpenAIBaseURL
		}
		if err := k.checkBaseURL(in.BaseURL); err != nil {
			return in, err
		}
	case ProviderGemini:
		if in.BaseURL != "" {
			return in, ErrInvalid{"base_url is only for openai-compatible providers"}
		}
		if in.Model == "" {
			in.Model = DefaultGeminiModel
		}
		if !GeminiModelName.MatchString(in.Model) {
			return in, ErrInvalid{"gemini model names use letters, digits, '.', '-' and '_'"}
		}
	default:
		return in, ErrInvalid{"provider must be openai or gemini"}
	}
	if len(in.Model) > 128 {
		return in, ErrInvalid{"model name is too long"}
	}
	if in.SendDimensions == nil {
		t := true
		in.SendDimensions = &t
	}
	return in, nil
}

func (k *Keys) checkBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ErrInvalid{"base_url must be an absolute URL"}
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ErrInvalid{"base_url must not carry credentials, a query or a fragment"}
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && k.AllowInternal:
	default:
		return ErrInvalid{"base_url must use https"}
	}
	return nil
}

// put seals and stores the key in tx. It returns the stored info.
func (k *Keys) put(ctx context.Context, tx pgx.Tx, tenant, by string, in KeyInput) (KeyInfo, error) {
	if !k.Enabled() {
		return KeyInfo{}, ErrInvalid{"this gateway can't store keys: it has no CONDUIT_SECRETS_KEY"}
	}
	in, err := k.normalise(in)
	if err != nil {
		return KeyInfo{}, err
	}
	sealed, err := k.box.Seal([]byte(in.APIKey), keyAAD(tenant))
	if err != nil {
		return KeyInfo{}, err
	}
	var baseURL *string
	if in.Provider == ProviderOpenAI {
		baseURL = &in.BaseURL
	}
	last4 := in.APIKey[len(in.APIKey)-4:]
	if _, err := tx.Exec(ctx, `
		INSERT INTO tenant_embedding_keys (tenant_id, provider, model, base_url, send_dimensions, key_sealed, key_last4, updated_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (tenant_id) DO UPDATE SET
			provider = EXCLUDED.provider, model = EXCLUDED.model, base_url = EXCLUDED.base_url,
			send_dimensions = EXCLUDED.send_dimensions, key_sealed = EXCLUDED.key_sealed,
			key_last4 = EXCLUDED.key_last4, updated_by = EXCLUDED.updated_by, updated_at = now()`,
		tenant, in.Provider, in.Model, baseURL, *in.SendDimensions, sealed, last4, by); err != nil {
		return KeyInfo{}, fmt.Errorf("store embeddings key: %w", err)
	}
	return k.Get(ctx, tx, tenant)
}

// QueryEmbedder implements BYOKSource: the tenant's provider client for
// queries in space, and its identity for the cache key.
func (k *Keys) QueryEmbedder(ctx context.Context, tenant string, space Space) (Embedder, string, error) {
	if !k.Enabled() {
		return nil, "", errors.New("the gateway has no CONDUIT_SECRETS_KEY")
	}
	var (
		provider, model string
		baseURL         *string
		sendDims        bool
		sealed          []byte
		last4           string
		updated         time.Time
	)
	err := k.pool.QueryRow(ctx, `
		SELECT provider, model, base_url, send_dimensions, key_sealed, key_last4, updated_at
		FROM tenant_embedding_keys WHERE tenant_id = $1`, tenant,
	).Scan(&provider, &model, &baseURL, &sendDims, &sealed, &last4, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", ErrNoKey
	}
	if err != nil {
		return nil, "", fmt.Errorf("read embeddings key: %w", err)
	}
	if provider != space.Provider {
		return nil, "", fmt.Errorf("the workspace's key is for %s, its space is %s", provider, space.Name)
	}
	key, err := k.box.Open(sealed, keyAAD(tenant))
	if err != nil {
		return nil, "", fmt.Errorf("embeddings key: %w", err)
	}
	identity := fmt.Sprintf("%s|%s|%s|%d", provider, model, last4, updated.UnixNano())
	switch provider {
	case ProviderOpenAI:
		o := OpenAI{BaseURL: DefaultOpenAIBaseURL, ModelName: model, APIKey: string(key), Timeout: k.Timeout, HTTP: k.http}
		if baseURL != nil {
			o.BaseURL = *baseURL
		}
		if sendDims {
			o.Dimensions = Width
		}
		return o, identity, nil
	case ProviderGemini:
		return Gemini{BaseURL: k.GeminiBaseURL, ModelName: model, APIKey: string(key), TaskType: GeminiQuery,
			Timeout: k.Timeout, HTTP: k.http}, identity, nil
	}
	return nil, "", fmt.Errorf("unknown provider %q", provider)
}
