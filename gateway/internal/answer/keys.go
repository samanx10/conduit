package answer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/secrets"
)

// KeyStore holds each tenant's BYOK provider key, sealed with the gateway's
// secrets key and bound to the tenant id. The plaintext key leaves this type
// only inside a provider client; KeyInfo, which is all the API ever returns,
// carries the last four characters.
type KeyStore struct {
	pool *pgxpool.Pool
	box  *secrets.Box
	// AllowHTTP permits a plain-http base URL (local OpenAI-compatible
	// servers in development) and lets provider clients dial internal
	// addresses. Off in production: the key would cross the network in the
	// clear, and a base_url could reach the private network.
	AllowHTTP        bool
	AnthropicBaseURL string
	AnthropicModel   string
	OpenAIModel      string
	GeminiBaseURL    string
	GeminiModel      string
}

func NewKeyStore(pool *pgxpool.Pool, box *secrets.Box) *KeyStore {
	return &KeyStore{
		pool: pool, box: box,
		AnthropicBaseURL: DefaultAnthropicBaseURL,
		AnthropicModel:   DefaultAnthropicModel,
		OpenAIModel:      DefaultOpenAIModel,
		GeminiBaseURL:    DefaultGeminiBaseURL,
		GeminiModel:      DefaultGeminiModel,
	}
}

var geminiModel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ErrDisabled means the gateway has no secrets key, so it can't store one.
var ErrDisabled = errors.New("BYOK is disabled: the gateway has no CONDUIT_SECRETS_KEY")

// ErrInvalidKey is a caller error in a PUT (unknown provider, bad URL, ...).
type ErrInvalidKey struct{ Reason string }

func (e ErrInvalidKey) Error() string { return e.Reason }

type KeyInfo struct {
	Configured bool       `json:"configured"`
	Provider   string     `json:"provider,omitempty"`
	Model      string     `json:"model,omitempty"`
	BaseURL    *string    `json:"base_url,omitempty"`
	Last4      string     `json:"last4,omitempty"`
	UpdatedAt  *time.Time `json:"updated_at,omitempty"`
	// Enabled is false when the gateway can't store keys at all.
	Enabled bool `json:"enabled"`
}

type KeyInput struct {
	Provider string `json:"provider"`
	APIKey   string `json:"api_key"`
	Model    string `json:"model"`
	BaseURL  string `json:"base_url"`
}

func (k *KeyStore) Enabled() bool { return k != nil && k.box != nil }

func (k *KeyStore) Get(ctx context.Context, tenant string) (KeyInfo, error) {
	info := KeyInfo{Enabled: k.Enabled()}
	var updated time.Time
	err := k.pool.QueryRow(ctx, `
		SELECT provider, model, base_url, key_last4, updated_at
		FROM tenant_model_keys WHERE tenant_id = $1`, tenant,
	).Scan(&info.Provider, &info.Model, &info.BaseURL, &info.Last4, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return info, nil
	}
	if err != nil {
		return KeyInfo{}, fmt.Errorf("read model key: %w", err)
	}
	info.Configured = true
	info.UpdatedAt = &updated
	return info, nil
}

// Put stores (or replaces) the tenant's key and writes a model_key.set admin
// event in the same transaction. The event names the provider, model and the
// key's last four characters, never the key.
func (k *KeyStore) Put(ctx context.Context, tenant string, by adminlog.Actor, in KeyInput) (KeyInfo, error) {
	if !k.Enabled() {
		return KeyInfo{}, ErrDisabled
	}
	in.APIKey = strings.TrimSpace(in.APIKey)
	in.Model = strings.TrimSpace(in.Model)
	in.BaseURL = strings.TrimSpace(in.BaseURL)
	if len(in.APIKey) < 8 || len(in.APIKey) > 512 {
		return KeyInfo{}, ErrInvalidKey{"api_key must be 8 to 512 characters"}
	}
	var baseURL *string
	switch in.Provider {
	case ProviderAnthropic:
		if in.BaseURL != "" {
			return KeyInfo{}, ErrInvalidKey{"base_url is only for openai-compatible providers"}
		}
		if in.Model == "" {
			in.Model = k.AnthropicModel
		}
	case ProviderGemini:
		if in.BaseURL != "" {
			return KeyInfo{}, ErrInvalidKey{"base_url is only for openai-compatible providers"}
		}
		if in.Model == "" {
			in.Model = k.GeminiModel
		}
		// The model name becomes a path segment of the request URL.
		if !geminiModel.MatchString(in.Model) {
			return KeyInfo{}, ErrInvalidKey{"gemini model names use letters, digits, '.', '-' and '_'"}
		}
	case ProviderOpenAI:
		if in.Model == "" {
			in.Model = k.OpenAIModel
		}
		if in.BaseURL == "" {
			in.BaseURL = DefaultOpenAIBaseURL
		}
		if err := k.checkBaseURL(in.BaseURL); err != nil {
			return KeyInfo{}, err
		}
		baseURL = &in.BaseURL
	default:
		return KeyInfo{}, ErrInvalidKey{"provider must be anthropic, openai or gemini"}
	}
	if len(in.Model) > 128 {
		return KeyInfo{}, ErrInvalidKey{"model name is too long"}
	}

	sealed, err := k.box.Seal([]byte(in.APIKey), []byte(tenant))
	if err != nil {
		return KeyInfo{}, err
	}
	last4 := in.APIKey[len(in.APIKey)-4:]

	tx, err := k.pool.Begin(ctx)
	if err != nil {
		return KeyInfo{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, $1) ON CONFLICT (id) DO NOTHING`, tenant); err != nil {
		return KeyInfo{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO tenant_model_keys (tenant_id, provider, model, base_url, key_sealed, key_last4, updated_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (tenant_id) DO UPDATE SET
			provider = EXCLUDED.provider, model = EXCLUDED.model, base_url = EXCLUDED.base_url,
			key_sealed = EXCLUDED.key_sealed, key_last4 = EXCLUDED.key_last4,
			updated_by = EXCLUDED.updated_by, updated_at = now()`,
		tenant, in.Provider, in.Model, baseURL, sealed, last4, by.ID); err != nil {
		return KeyInfo{}, fmt.Errorf("store model key: %w", err)
	}
	detail := map[string]any{"provider": in.Provider, "model": in.Model, "key_last4": last4}
	if baseURL != nil {
		detail["base_url"] = *baseURL
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.ModelKeySet, adminlog.TargetModelKey, tenant, detail)); err != nil {
		return KeyInfo{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return KeyInfo{}, err
	}
	return k.Get(ctx, tenant)
}

// Delete clears the tenant's key. Clearing a key that is set writes a
// model_key.clear admin event; clearing nothing writes nothing.
func (k *KeyStore) Delete(ctx context.Context, tenant string, by adminlog.Actor) error {
	tx, err := k.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	var provider string
	err = tx.QueryRow(ctx, `DELETE FROM tenant_model_keys WHERE tenant_id = $1 RETURNING provider`, tenant).Scan(&provider)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.ModelKeyClear, adminlog.TargetModelKey, tenant,
		map[string]any{"provider": provider})); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (k *KeyStore) checkBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ErrInvalidKey{"base_url must be an absolute URL"}
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ErrInvalidKey{"base_url must not carry credentials, a query or a fragment"}
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && k.AllowHTTP:
	default:
		return ErrInvalidKey{"base_url must use https"}
	}
	return nil
}

// httpClient is the provider client for this store: the internal-address
// guard is lifted only in dev mode, alongside plain http.
func (k *KeyStore) httpClient() *http.Client {
	if k.AllowHTTP {
		return devHTTP
	}
	return defaultHTTP
}

// ModelFor returns the tenant's provider client, or nil when it has no key
// (or the gateway can't decrypt keys), meaning the offline fake.
func (k *KeyStore) ModelFor(ctx context.Context, tenant string) (AnswerModel, error) {
	if !k.Enabled() {
		return nil, nil
	}
	var (
		provider, model string
		baseURL         *string
		sealed          []byte
	)
	err := k.pool.QueryRow(ctx, `
		SELECT provider, model, base_url, key_sealed FROM tenant_model_keys WHERE tenant_id = $1`, tenant,
	).Scan(&provider, &model, &baseURL, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read model key: %w", err)
	}
	key, err := k.box.Open(sealed, []byte(tenant))
	if err != nil {
		// Rotated or wrong gateway key. Failing is better than silently
		// answering with the fake when the tenant expects their provider.
		return nil, fmt.Errorf("model key for tenant: %w", err)
	}
	switch provider {
	case ProviderAnthropic:
		return Anthropic{BaseURL: k.AnthropicBaseURL, Model: model, APIKey: string(key), HTTP: k.httpClient()}, nil
	case ProviderOpenAI:
		u := DefaultOpenAIBaseURL
		if baseURL != nil {
			u = *baseURL
		}
		return OpenAI{BaseURL: u, Model: model, APIKey: string(key), HTTP: k.httpClient()}, nil
	case ProviderGemini:
		return Gemini{BaseURL: k.GeminiBaseURL, Model: model, APIKey: string(key), HTTP: k.httpClient()}, nil
	}
	return nil, fmt.Errorf("unknown provider %q", provider)
}
