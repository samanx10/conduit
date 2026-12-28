// Package config reads the gateway's environment once, at startup.
package config

import (
	"fmt"
	"net/url"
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

	// Deprecated (ADR-009): the model is per embedding space now. Kept for
	// one release: EMBEDDING_DIM must be 768 and EMBEDDING_MODEL, if set to
	// anything but hashing-v1, is refused with a pointer to the new config.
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

	// Postgres pool (store.Options).
	DB DB

	// METRICS_TOKEN: GET /metrics wants "Authorization: Bearer <token>".
	// Unset: /metrics is open with CONDUIT_DEV=1 and off (404) otherwise.
	MetricsToken string

	// Agent onboarding and credentials (Phase 8 W2): see Agents.
	Agents Agents

	// Oversight (Phase 8 W3): notifications, expirer, sweeper (oversight.go).
	Oversight Oversight
	// Upstreams (Phase 11): workspaces' own MCP servers (upstreams.go).
	Upstreams Upstreams

	// Embedding spaces (Phase 8 W5, ADR-009).
	Embeddings Embeddings
}

// DB sizes the pool and bounds each statement. A query past the statement
// timeout, or a lock wait past the lock timeout, fails instead of holding a
// connection; the few slow operations lift them for their own transaction.
type DB struct {
	MaxConns          int32         // DB_MAX_CONNS, default 20
	MinIdleConns      int32         // DB_MIN_IDLE_CONNS, default 2
	MaxConnIdleTime   time.Duration // DB_MAX_CONN_IDLE, default 5m
	MaxConnLifetime   time.Duration // DB_MAX_CONN_LIFETIME, default 1h
	HealthCheckPeriod time.Duration // DB_HEALTH_CHECK, default 30s
	StatementTimeout  time.Duration // DB_STATEMENT_TIMEOUT, default 5s (0: server default)
	LockTimeout       time.Duration // DB_LOCK_TIMEOUT, default 2s (0: server default)
}

// Agents is the W2 block: public URLs for connect snippets, agent caps,
// rotation, MCP keys and the token endpoint's per-IP limit (loadAgents).
type Agents struct {
	// PublicURL is where agents reach this gateway (GATEWAY_PUBLIC_URL,
	// default http://localhost:8001). Every snippet, the connection string
	// and the well-known documents use it; it is never guessed from a request.
	PublicURL string
	// WebURL is the Conduit web app (CONDUIT_WEB_URL, default AUTH_ISSUER).
	WebURL string
	// SecretPepper switches new client secrets to HMAC-SHA256 (ADR-010).
	SecretPepper string // CONDUIT_SECRET_PEPPER, base64 >= 32 bytes; empty keeps argon2id
	// RotateOverlap is how long a rotated secret keeps working (ROTATE_OVERLAP, default 10m, at most 24h).
	RotateOverlap time.Duration
	// MaxAgents caps a workspace's active agents (TENANT_MAX_AGENTS, default 100; 0: no cap).
	MaxAgents int
	// MCPKeyTTL is a new MCP key's default lifetime (MCP_KEY_TTL, default 2160h = 90 days, at most 8760h).
	MCPKeyTTL time.Duration
	// The per-IP /oauth/token limit, charged only by failed attempts
	// (OAUTH_IP_RATE_PER_MINUTE default 300, OAUTH_IP_RATE_BURST default 60).
	// OAUTH_RATE_PER_MINUTE / OAUTH_RATE_BURST stay the per-client_id limit.
	OAuthIPRatePerMinute int
	OAuthIPRateBurst     int
}

// Embeddings configures query embedding. Which space a tenant searches is in
// the database (embedding_spaces, tenants.embedding_space); this is how the
// gateway reaches the models.
type Embeddings struct {
	// EMBEDDER_URL: the local sidecar (embedder/), e.g. http://embedder:8090.
	// Empty: local spaces are unavailable and their tenants search keyword-only.
	EmbedderURL string
	// EMBED_QUERY_TIMEOUT (250ms) bounds one sidecar call; EMBED_BYOK_TIMEOUT
	// (2s) one call to a workspace's own provider. Past it the search degrades.
	QueryTimeout time.Duration
	BYOKTimeout  time.Duration
	// EMBED_CACHE_SIZE: query vectors kept in memory (10000; 0 disables).
	CacheSize int
	// RETRIEVAL_EF_SEARCH: hnsw.ef_search per search (100).
	EFSearch int
	// ALLOW_BYOK_EMBEDDINGS (true): workspaces may embed with their own
	// provider, which sends their document text to it. false is the
	// operator's kill switch: BYOK spaces then search keyword-only.
	AllowBYOK bool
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
	if c.DB, err = loadDB(); err != nil {
		return Config{}, err
	}
	c.MetricsToken = env("METRICS_TOKEN", "")
	if err := loadAgents(&c); err != nil {
		return Config{}, err
	}
	if err := loadUpstreams(&c); err != nil {
		return Config{}, err
	}
	if err := loadOversight(&c); err != nil {
		return Config{}, err
	}
	if c.Embeddings, err = loadEmbeddings(); err != nil {
		return Config{}, err
	}
	return c, nil
}

func loadDB() (DB, error) {
	var d DB
	maxConns, err := strconv.Atoi(env("DB_MAX_CONNS", "20"))
	if err != nil || maxConns < 1 || maxConns > 1000 {
		return DB{}, fmt.Errorf("DB_MAX_CONNS must be a whole number from 1 to 1000")
	}
	idle, err := strconv.Atoi(env("DB_MIN_IDLE_CONNS", "2"))
	if err != nil || idle < 0 || idle > maxConns {
		return DB{}, fmt.Errorf("DB_MIN_IDLE_CONNS must be a whole number from 0 to DB_MAX_CONNS")
	}
	d.MaxConns, d.MinIdleConns = int32(maxConns), int32(idle)
	for _, v := range []struct {
		key, fallback string
		dst           *time.Duration
		least         time.Duration
	}{
		{"DB_MAX_CONN_IDLE", "5m", &d.MaxConnIdleTime, time.Second},
		{"DB_MAX_CONN_LIFETIME", "1h", &d.MaxConnLifetime, time.Minute},
		{"DB_HEALTH_CHECK", "30s", &d.HealthCheckPeriod, time.Second},
		{"DB_STATEMENT_TIMEOUT", "5s", &d.StatementTimeout, 0},
		{"DB_LOCK_TIMEOUT", "2s", &d.LockTimeout, 0},
	} {
		x, err := time.ParseDuration(env(v.key, v.fallback))
		if err != nil || x < v.least || (x > 0 && x < time.Millisecond) {
			return DB{}, fmt.Errorf("%s must be a duration such as %s", v.key, v.fallback)
		}
		*v.dst = x
	}
	return d, nil
}

func loadAgents(c *Config) error {
	a := &c.Agents
	a.PublicURL = strings.TrimRight(env("GATEWAY_PUBLIC_URL", "http://localhost:8001"), "/")
	a.WebURL = strings.TrimRight(env("CONDUIT_WEB_URL", c.AuthIssuer), "/")
	for name, v := range map[string]string{"GATEWAY_PUBLIC_URL": a.PublicURL, "CONDUIT_WEB_URL": a.WebURL} {
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("%s must be an http(s) URL with no query, got %q", name, v)
		}
	}
	a.SecretPepper = os.Getenv("CONDUIT_SECRET_PEPPER")
	var err error
	if a.RotateOverlap, err = time.ParseDuration(env("ROTATE_OVERLAP", "10m")); err != nil || a.RotateOverlap < 0 || a.RotateOverlap > 24*time.Hour {
		return fmt.Errorf("ROTATE_OVERLAP must be a duration between 0s and 24h")
	}
	if a.MaxAgents, err = strconv.Atoi(env("TENANT_MAX_AGENTS", "100")); err != nil || a.MaxAgents < 0 {
		return fmt.Errorf("TENANT_MAX_AGENTS must be a non-negative integer (0 means no cap)")
	}
	if a.MCPKeyTTL, err = time.ParseDuration(env("MCP_KEY_TTL", "2160h")); err != nil || a.MCPKeyTTL < time.Hour || a.MCPKeyTTL > 8760*time.Hour {
		return fmt.Errorf("MCP_KEY_TTL must be a duration between 1h and 8760h (a year)")
	}
	if a.OAuthIPRatePerMinute, err = strconv.Atoi(env("OAUTH_IP_RATE_PER_MINUTE", "300")); err != nil || a.OAuthIPRatePerMinute <= 0 {
		return fmt.Errorf("OAUTH_IP_RATE_PER_MINUTE must be a positive integer")
	}
	if a.OAuthIPRateBurst, err = strconv.Atoi(env("OAUTH_IP_RATE_BURST", "60")); err != nil || a.OAuthIPRateBurst <= 0 {
		return fmt.Errorf("OAUTH_IP_RATE_BURST must be a positive integer")
	}
	return nil
}

// Required lists what a deployment must set itself: without CONDUIT_DEV=1
// none of them may fall back to its laptop default (a gateway that quietly
// connects to 127.0.0.1, or trusts a localhost issuer, is worse than one
// that does not start). CONDUIT_DEV_EPHEMERAL_AGENT_KEY=1 is an explicit
// choice of a throwaway agent key and counts as setting one.
var Required = []string{"DATABASE_URL", "REDIS_URL", "AUTH_JWKS_URL", "AUTH_ISSUER", "CONDUIT_AGENT_SIGNING_KEY"}

// Missing names every required variable that is unset, all at once, so a
// first deploy fails once with the full list instead of once per variable.
// Empty with CONDUIT_DEV=1.
func Missing(getenv func(string) string) []string {
	if strings.TrimSpace(getenv("CONDUIT_DEV")) == "1" {
		return nil
	}
	var out []string
	for _, k := range Required {
		if strings.TrimSpace(getenv(k)) != "" {
			continue
		}
		if k == "CONDUIT_AGENT_SIGNING_KEY" && strings.TrimSpace(getenv("CONDUIT_DEV_EPHEMERAL_AGENT_KEY")) == "1" {
			continue
		}
		out = append(out, k)
	}
	return out
}

// CheckRequired is Missing for this process, as an error.
func CheckRequired() error {
	if missing := Missing(os.Getenv); len(missing) > 0 {
		return fmt.Errorf("missing required settings: %s (set them, or CONDUIT_DEV=1 on a laptop to use the local defaults)",
			strings.Join(missing, ", "))
	}
	return nil
}

// Summary is what the gateway logs at startup: enough to see which database,
// Redis, issuer and limits it runs with, and never a password or a key (only
// whether one is set).
func (c Config) Summary() []any {
	agentKey := "unset"
	switch {
	case c.AgentSigningKey != "":
		agentKey = "set"
	case c.AgentDevEphemeralKey:
		agentKey = "ephemeral"
	}
	storage := "local " + c.UploadDir
	if c.Storage == "s3" {
		storage = "s3 " + c.S3.Bucket
	}
	return []any{
		"addr", c.Addr,
		"dev", c.Dev,
		"database", redactURL(c.DatabaseURL),
		"redis", redactURL(c.RedisURL),
		"auth_jwks_url", redactURL(c.AuthJWKSURL),
		"auth_issuer", c.AuthIssuer,
		"auth_audience", c.AuthAudience,
		"cors_origins", c.CORSOrigins,
		"storage", storage,
		"agent_signing_key", agentKey,
		"secrets_key", setOrUnset(c.SecretsKey),
		"metrics_token", setOrUnset(c.MetricsToken),
		"db_max_conns", c.DB.MaxConns,
		"db_statement_timeout", c.DB.StatementTimeout.String(),
		"db_lock_timeout", c.DB.LockTimeout.String(),
		"trust_proxy", c.TrustProxy,
	}
}

func setOrUnset(v string) string {
	if v == "" {
		return "unset"
	}
	return "set"
}

// redactURL hides a URL's password and any query parameter that could hold
// one; something that does not parse is not shown at all.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return "(not a URL)"
	}
	if q := u.Query(); len(q) > 0 {
		for k := range q {
			if lk := strings.ToLower(k); strings.Contains(lk, "pass") || strings.Contains(lk, "secret") || strings.Contains(lk, "token") || strings.Contains(lk, "key") {
				q.Set(k, "xxxxx")
			}
		}
		u.RawQuery = q.Encode()
	}
	return u.Redacted()
}

func loadEmbeddings() (Embeddings, error) {
	e := Embeddings{EmbedderURL: strings.TrimRight(env("EMBEDDER_URL", ""), "/")}
	if e.EmbedderURL != "" && !strings.HasPrefix(e.EmbedderURL, "http://") && !strings.HasPrefix(e.EmbedderURL, "https://") {
		return Embeddings{}, fmt.Errorf("EMBEDDER_URL must be an http(s) URL")
	}
	var err error
	if e.QueryTimeout, err = time.ParseDuration(env("EMBED_QUERY_TIMEOUT", "250ms")); err != nil || e.QueryTimeout <= 0 {
		return Embeddings{}, fmt.Errorf("EMBED_QUERY_TIMEOUT must be a positive duration")
	}
	if e.BYOKTimeout, err = time.ParseDuration(env("EMBED_BYOK_TIMEOUT", "2s")); err != nil || e.BYOKTimeout <= 0 {
		return Embeddings{}, fmt.Errorf("EMBED_BYOK_TIMEOUT must be a positive duration")
	}
	if e.CacheSize, err = strconv.Atoi(env("EMBED_CACHE_SIZE", "10000")); err != nil || e.CacheSize < 0 {
		return Embeddings{}, fmt.Errorf("EMBED_CACHE_SIZE must be a non-negative integer")
	}
	if e.EFSearch, err = strconv.Atoi(env("RETRIEVAL_EF_SEARCH", "100")); err != nil || e.EFSearch < 1 || e.EFSearch > 1000 {
		return Embeddings{}, fmt.Errorf("RETRIEVAL_EF_SEARCH must be between 1 and 1000")
	}
	if e.AllowBYOK, err = strconv.ParseBool(env("ALLOW_BYOK_EMBEDDINGS", "true")); err != nil {
		return Embeddings{}, fmt.Errorf("ALLOW_BYOK_EMBEDDINGS must be true or false")
	}
	return e, nil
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
