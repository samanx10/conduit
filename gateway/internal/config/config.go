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
	Addr string
	// DATABASE_URL: the login a service runs as. In a deployment that is a
	// runtime login (conduit_gateway_login), never the owner of the tables.
	DatabaseURL string
	// MIGRATE_DATABASE_URL: the schema owner, for cmd/migrate only. Falls back
	// to DATABASE_URL, so one variable still works on a laptop.
	MigrateDatabaseURL string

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
	Storage          string  // STORAGE: local (default) or s3
	UploadDir        string  // UPLOAD_DIR, local storage for uploads
	S3               S3      // S3_*, when STORAGE=s3
	IngestTrigger    string  // INGEST_TRIGGER: poll (default)
	MaxUploadBytes   int64   // UPLOAD_MAX_MB, default 20
	TenantMaxDocs    int     // TENANT_MAX_DOCUMENTS, default 500 (0: no cap)
	TenantMaxBytes   int64   // TENANT_MAX_BYTES, default 1 GiB (0: no cap)
	UploadPerHour    int     // UPLOAD_RATE_PER_HOUR per user, default 30
	AnswerMinScore   float64 // ANSWER_MIN_SCORE, evidence threshold
	SecretsKey       string  // CONDUIT_SECRETS_KEY, base64 32 bytes; empty disables BYOK
	Dev              bool    // CONDUIT_DEV=1: insecure dev secrets key, http base URLs
	AnthropicBaseURL string  // ANTHROPIC_BASE_URL
	AnthropicModel   string  // ANTHROPIC_MODEL, default claude-sonnet-5-5
	OpenAIModel      string  // OPENAI_MODEL
	GeminiBaseURL    string  // GEMINI_BASE_URL
	GeminiModel      string  // GEMINI_MODEL

	// Machine auth and the governed tool path (/oauth/token, /mcp).
	AgentSigningKey      string // CONDUIT_AGENT_SIGNING_KEY: base64 Ed25519 seed or PEM
	AgentDevEphemeralKey bool   // CONDUIT_DEV_EPHEMERAL_AGENT_KEY=1: dev only, logged
	AgentIssuer          string
	AgentAudience        string
	AgentTokenTTL        time.Duration
	RedisURL             string
	RateLimitPerMinute   int
	RateLimitBurst       int
	// Per agent over every tool, checked before the grant stage, refused
	// calls included (CD-014).
	AgentRatePerMinute int // AGENT_RATE_PER_MINUTE, default 300
	AgentRateBurst     int // AGENT_RATE_BURST, default 60
	// /oauth/token limits, applied per client IP and per client_id.
	OAuthRatePerMinute int  // OAUTH_RATE_PER_MINUTE, default 10
	OAuthRateBurst     int  // OAUTH_RATE_BURST, default 5
	TrustProxy         bool // TRUST_PROXY=1: client IP from X-Forwarded-For

	// Approvals (Phase 4): how long a held high-risk call waits for a person.
	ApprovalTTL time.Duration // APPROVAL_TTL, default 24h
}

// S3 selects an S3-compatible bucket for uploads. The credentials use the
// standard AWS variable names, so the ingest worker reads the same ones.
type S3 struct {
	Endpoint     string // S3_ENDPOINT; empty means AWS S3 in Region
	Region       string // S3_REGION, default us-east-1 ("auto" for R2)
	Bucket       string // S3_BUCKET
	Prefix       string // S3_PREFIX, optional key prefix
	PathStyle    bool   // S3_PATH_STYLE=true for MinIO and most self-hosted stores
	AccessKeyID  string // AWS_ACCESS_KEY_ID
	SecretKey    string // AWS_SECRET_ACCESS_KEY
	SessionToken string // AWS_SESSION_TOKEN, optional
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

	c.MigrateDatabaseURL = env("MIGRATE_DATABASE_URL", c.DatabaseURL)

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
	// Revocation is checked per call, but a leaked token is still a bearer
	// credential until it expires: no day-long (or negative) lifetimes.
	if c.AgentTokenTTL < time.Minute || c.AgentTokenTTL > 24*time.Hour {
		return Config{}, fmt.Errorf("AGENT_TOKEN_TTL must be between 1m and 24h, got %s", c.AgentTokenTTL)
	}
	if c.OAuthRatePerMinute, err = strconv.Atoi(env("OAUTH_RATE_PER_MINUTE", "10")); err != nil || c.OAuthRatePerMinute <= 0 {
		return Config{}, fmt.Errorf("OAUTH_RATE_PER_MINUTE must be a positive integer")
	}
	if c.OAuthRateBurst, err = strconv.Atoi(env("OAUTH_RATE_BURST", "5")); err != nil || c.OAuthRateBurst <= 0 {
		return Config{}, fmt.Errorf("OAUTH_RATE_BURST must be a positive integer")
	}
	c.TrustProxy = env("TRUST_PROXY", "") == "1"
	if c.RateLimitPerMinute, err = strconv.Atoi(env("RATE_LIMIT_PER_MINUTE", "120")); err != nil || c.RateLimitPerMinute <= 0 {
		return Config{}, fmt.Errorf("RATE_LIMIT_PER_MINUTE must be a positive integer")
	}
	if c.RateLimitBurst, err = strconv.Atoi(env("RATE_LIMIT_BURST", "20")); err != nil || c.RateLimitBurst <= 0 {
		return Config{}, fmt.Errorf("RATE_LIMIT_BURST must be a positive integer")
	}
	if c.AgentRatePerMinute, err = strconv.Atoi(env("AGENT_RATE_PER_MINUTE", "300")); err != nil || c.AgentRatePerMinute <= 0 {
		return Config{}, fmt.Errorf("AGENT_RATE_PER_MINUTE must be a positive integer")
	}
	if c.AgentRateBurst, err = strconv.Atoi(env("AGENT_RATE_BURST", "60")); err != nil || c.AgentRateBurst <= 0 {
		return Config{}, fmt.Errorf("AGENT_RATE_BURST must be a positive integer")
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
	if c.TenantMaxDocs, err = strconv.Atoi(env("TENANT_MAX_DOCUMENTS", "500")); err != nil || c.TenantMaxDocs < 0 {
		return fmt.Errorf("TENANT_MAX_DOCUMENTS must be a non-negative integer (0 means no cap)")
	}
	if c.TenantMaxBytes, err = strconv.ParseInt(env("TENANT_MAX_BYTES", strconv.Itoa(1<<30)), 10, 64); err != nil || c.TenantMaxBytes < 0 {
		return fmt.Errorf("TENANT_MAX_BYTES must be a non-negative number of bytes (0 means no cap)")
	}
	if c.UploadPerHour, err = strconv.Atoi(env("UPLOAD_RATE_PER_HOUR", "30")); err != nil || c.UploadPerHour <= 0 {
		return fmt.Errorf("UPLOAD_RATE_PER_HOUR must be a positive integer")
	}
	if c.AnswerMinScore, err = strconv.ParseFloat(env("ANSWER_MIN_SCORE", "0"), 64); err != nil {
		return fmt.Errorf("ANSWER_MIN_SCORE: %w", err)
	}
	c.Reranker = env("RERANKER", "off")
	c.UploadDir = env("UPLOAD_DIR", "../.data/uploads")
	c.Storage = env("STORAGE", "local")
	if c.Storage != "local" && c.Storage != "s3" {
		return fmt.Errorf("STORAGE must be local or s3")
	}
	pathStyle, err := strconv.ParseBool(env("S3_PATH_STYLE", "false"))
	if err != nil {
		return fmt.Errorf("S3_PATH_STYLE must be true or false")
	}
	c.S3 = S3{
		Endpoint:     env("S3_ENDPOINT", ""),
		Region:       env("S3_REGION", "us-east-1"),
		Bucket:       env("S3_BUCKET", ""),
		Prefix:       env("S3_PREFIX", ""),
		PathStyle:    pathStyle,
		AccessKeyID:  env("AWS_ACCESS_KEY_ID", ""),
		SecretKey:    env("AWS_SECRET_ACCESS_KEY", ""),
		SessionToken: env("AWS_SESSION_TOKEN", ""),
	}
	c.IngestTrigger = env("INGEST_TRIGGER", "poll")
	c.SecretsKey = env("CONDUIT_SECRETS_KEY", "")
	c.Dev = env("CONDUIT_DEV", "") == "1"
	c.AnthropicBaseURL = env("ANTHROPIC_BASE_URL", "https://api.anthropic.com")
	c.AnthropicModel = env("ANTHROPIC_MODEL", "claude-sonnet-5-5")
	c.OpenAIModel = env("OPENAI_MODEL", "gpt-4.1-mini")
	c.GeminiBaseURL = env("GEMINI_BASE_URL", "https://generativelanguage.googleapis.com")
	c.GeminiModel = env("GEMINI_MODEL", "gemini-3.5-flash")
	return nil
}
