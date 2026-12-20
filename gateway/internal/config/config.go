// Package config reads the gateway's environment once, at startup.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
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
