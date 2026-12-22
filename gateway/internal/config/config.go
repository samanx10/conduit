// Package config reads the gateway's environment once, at startup.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Addr        string
	DatabaseURL string

	// Human tokens: minted by the web app (Better Auth JWT plugin) and verified
	// against its JWKS. Agent (machine) tokens are a separate audience and are
	// issued by the gateway itself; they are never accepted here.
	AuthJWKSURL  string
	AuthIssuer   string
	AuthAudience string
	TenantClaim  string

	CORSOrigins []string

	// Must match the settings row written by db/migrations, or retrieval
	// silently compares vectors from two different models.
	EmbeddingModel   string
	EmbeddingDim     int
	TextSearchConfig string

	// Retrieval and answers (Phase 2).
	RRFK             int     // RRF_K, default 60 (ADR-005)
	Reranker         string  // RERANKER: off (default) or overlap
	UploadDir        string  // UPLOAD_DIR, local storage for uploads
	MaxUploadBytes   int64   // UPLOAD_MAX_MB, default 20
	AnswerMinScore   float64 // ANSWER_MIN_SCORE, evidence threshold
	SecretsKey       string  // CONDUIT_SECRETS_KEY, base64 32 bytes; empty disables BYOK
	Dev              bool    // CONDUIT_DEV=1: insecure dev secrets key, http base URLs
	AnthropicBaseURL string  // ANTHROPIC_BASE_URL
	AnthropicModel   string  // ANTHROPIC_MODEL, default claude-sonnet-5-5
	OpenAIModel      string  // OPENAI_MODEL

	// Machine auth and the governed tool path (/oauth/token, /mcp).
	AgentSigningKey      string // CONDUIT_AGENT_SIGNING_KEY: base64 Ed25519 seed or PEM
	AgentDevEphemeralKey bool   // CONDUIT_DEV_EPHEMERAL_AGENT_KEY=1: dev only, logged
	AgentIssuer          string
	AgentAudience        string
	AgentTokenTTL        time.Duration
	RedisURL             string
	RateLimitPerMinute   int
	RateLimitBurst       int

	// Approvals (Phase 4): how long a held high-risk call waits for a person.
	ApprovalTTL time.Duration // APPROVAL_TTL, default 24h
}

func Load() (Config, error) {
	c := Config{
		Addr:             env("ADDR", ":8001"),
		DatabaseURL:      env("DATABASE_URL", "postgres://conduit:conduit@127.0.0.1:15433/conduit"),
		AuthJWKSURL:      env("AUTH_JWKS_URL", "http://localhost:3001/api/auth/jwks"),
		AuthIssuer:       env("AUTH_ISSUER", "http://localhost:3001"),
		AuthAudience:     env("AUTH_AUDIENCE", "conduit-api"),
		TenantClaim:      env("TENANT_CLAIM", "tenant"),
		CORSOrigins:      splitList(env("CORS_ORIGINS", "http://localhost:3001")),
		EmbeddingModel:   env("EMBEDDING_MODEL", "hashing-v1"),
		TextSearchConfig: env("TEXT_SEARCH_CONFIG", "english"),
	}

	dim, err := strconv.Atoi(env("EMBEDDING_DIM", "768"))
	if err != nil {
		return Config{}, fmt.Errorf("EMBEDDING_DIM: %w", err)
	}
	c.EmbeddingDim = dim

	if err := loadRetrieval(&c); err != nil {
		return Config{}, err
	}
	c.AgentSigningKey = os.Getenv("CONDUIT_AGENT_SIGNING_KEY")
	c.AgentDevEphemeralKey = env("CONDUIT_DEV_EPHEMERAL_AGENT_KEY", "") == "1"
	c.AgentIssuer = env("AGENT_ISSUER", "conduit-gateway")
	c.AgentAudience = env("AGENT_AUDIENCE", "conduit")
	c.RedisURL = env("REDIS_URL", "redis://127.0.0.1:16379/0")
	if c.AgentTokenTTL, err = time.ParseDuration(env("AGENT_TOKEN_TTL", "10m")); err != nil {
		return Config{}, fmt.Errorf("AGENT_TOKEN_TTL: %w", err)
	}
	if c.RateLimitPerMinute, err = strconv.Atoi(env("RATE_LIMIT_PER_MINUTE", "120")); err != nil || c.RateLimitPerMinute <= 0 {
		return Config{}, fmt.Errorf("RATE_LIMIT_PER_MINUTE must be a positive integer")
	}
	if c.RateLimitBurst, err = strconv.Atoi(env("RATE_LIMIT_BURST", "20")); err != nil || c.RateLimitBurst <= 0 {
		return Config{}, fmt.Errorf("RATE_LIMIT_BURST must be a positive integer")
	}
	if c.ApprovalTTL, err = time.ParseDuration(env("APPROVAL_TTL", "24h")); err != nil || c.ApprovalTTL < time.Second {
		return Config{}, fmt.Errorf("APPROVAL_TTL must be a duration of at least 1s")
	}
	return c, nil
}

func env(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func splitList(v string) []string {
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func loadRetrieval(c *Config) error {
	var err error
	if c.RRFK, err = strconv.Atoi(env("RRF_K", "60")); err != nil || c.RRFK <= 0 {
		return fmt.Errorf("RRF_K must be a positive integer")
	}
	mb, err := strconv.Atoi(env("UPLOAD_MAX_MB", "20"))
	if err != nil || mb <= 0 {
		return fmt.Errorf("UPLOAD_MAX_MB must be a positive integer")
	}
	c.MaxUploadBytes = int64(mb) << 20
	if c.AnswerMinScore, err = strconv.ParseFloat(env("ANSWER_MIN_SCORE", "0"), 64); err != nil {
		return fmt.Errorf("ANSWER_MIN_SCORE: %w", err)
	}
	c.Reranker = env("RERANKER", "off")
	c.UploadDir = env("UPLOAD_DIR", "../.data/uploads")
	c.SecretsKey = env("CONDUIT_SECRETS_KEY", "")
	c.Dev = env("CONDUIT_DEV", "") == "1"
	c.AnthropicBaseURL = env("ANTHROPIC_BASE_URL", "https://api.anthropic.com")
	c.AnthropicModel = env("ANTHROPIC_MODEL", "claude-sonnet-5-5")
	c.OpenAIModel = env("OPENAI_MODEL", "gpt-4.1-mini")
	return nil
}
