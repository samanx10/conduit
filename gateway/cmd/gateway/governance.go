package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/audit"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/config"
	"github.com/samanx10/conduit/gateway/internal/mcp"
	"github.com/samanx10/conduit/gateway/internal/netguard"
	"github.com/samanx10/conduit/gateway/internal/pipeline"
	"github.com/samanx10/conduit/gateway/internal/ratelimit"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/runner"
	"github.com/samanx10/conduit/gateway/internal/secrets"
	"github.com/samanx10/conduit/gateway/internal/server"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/tools"
	"github.com/samanx10/conduit/gateway/internal/upstream"
)

// governance wires the governed tool path: tool registry (built-in schemas
// compiled here, once) and each workspace's own tools on top, agent token key, Redis rate limiter, pipeline and /mcp.
func governance(ctx context.Context, cfg config.Config, st *store.Store, repo *retrieval.Repository, log *slog.Logger) (*server.Governance, func(), error) {
	rows, err := st.Tools(ctx, "")
	if err != nil {
		return nil, nil, fmt.Errorf("tool registry: %w", err)
	}
	builtins, err := tools.NewRegistry(rows, tools.Builtins(repo, st.Pool()), log)
	if err != nil {
		return nil, nil, fmt.Errorf("tool registry: %w", err)
	}
	servers, err := upstreams(cfg, st, log)
	if err != nil {
		return nil, nil, err
	}
	var bind tools.Binder
	if servers != nil {
		bind = servers.Bind
	}
	registry := tools.NewCatalog(builtins, st, bind, tools.DefaultCatalogTTL, log)
	held := approvals.New(st.Pool(), registry, st, cfg.ApprovalTTL, log)
	if servers != nil {
		servers.CloseCalls = held.CloseTools
	}
	if err := registry.AddSystem(approvals.StatusToolDef, held.StatusTool()); err != nil {
		return nil, nil, fmt.Errorf("tool registry: %w", err)
	}
	hasher, err := auth.NewSecretHasher(cfg.Agents.SecretPepper)
	if err != nil {
		return nil, nil, err
	}
	gov := &server.Governance{Upstreams: servers, Audit: audit.New(st.Pool()), Registry: registry, Approvals: held, Hasher: hasher,
		Agents: server.AgentSettings{
			PublicURL: cfg.Agents.PublicURL, WebURL: cfg.Agents.WebURL, RotateOverlap: cfg.Agents.RotateOverlap,
			MaxAgents: cfg.Agents.MaxAgents, MCPKeyTTL: cfg.Agents.MCPKeyTTL,
		}}
	if !hasher.Peppered() {
		log.Info("client secrets use argon2id; set CONDUIT_SECRET_PEPPER for HMAC-SHA256 (ADR-010)")
	}

	var key *auth.AgentKey
	switch {
	case cfg.AgentSigningKey != "":
		if key, err = auth.LoadAgentKey(cfg.AgentSigningKey); err != nil {
			return nil, nil, err
		}
	case cfg.AgentDevEphemeralKey:
		if key, err = auth.GenerateAgentKey(); err != nil {
			return nil, nil, err
		}
		log.Warn("DEV: using an ephemeral agent signing key; agent tokens stop working on restart",
			"flag", "CONDUIT_DEV_EPHEMERAL_AGENT_KEY")
	default:
		log.Warn("machine auth disabled: set CONDUIT_AGENT_SIGNING_KEY (or, on a laptop, CONDUIT_DEV_EPHEMERAL_AGENT_KEY=1); /oauth/token and /mcp answer 503")
		return gov, func() {}, nil
	}

	opts, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		return nil, nil, fmt.Errorf("REDIS_URL: %w", err)
	}
	rdb := redis.NewClient(opts)
	if err := rdb.Ping(ctx).Err(); err != nil {
		// Not fatal at startup: the rate-limit stage fails closed per call.
		log.Error("redis unreachable; tool calls will fail closed until it is back", "error", err)
	}

	tokens := auth.NewAgentTokens(key, cfg.AgentIssuer, cfg.AgentAudience, cfg.AgentTokenTTL)
	limiter := pipeline.Limiter{
		Store:    ratelimit.NewRedis(rdb),
		Limit:    ratelimit.Limit{PerMinute: cfg.RateLimitPerMinute, Burst: cfg.RateLimitBurst},
		PerAgent: ratelimit.Limit{PerMinute: cfg.AgentRatePerMinute, Burst: cfg.AgentRateBurst},
	}
	pipe := pipeline.New(registry, st, limiter, held, gov.Audit, log)
	activity := st.NewActivity(time.Minute, log)
	authn := pipeline.Authenticator{Tokens: tokens, Agents: st, Keys: st, Seen: activity}

	gov.Tokens, gov.Key = tokens, key
	gov.RunnerAuth = &authn
	if servers != nil {
		servers.RunnerQueue = &runner.Queue{Redis: rdb}
		held.CheckAvailable = servers.CanApprove
	}
	gov.TokenLimiter = ratelimit.NewRedis(rdb)
	gov.TokenLimit = ratelimit.Limit{PerMinute: cfg.OAuthRatePerMinute, Burst: cfg.OAuthRateBurst}
	gov.TokenIPLimit = ratelimit.Limit{PerMinute: cfg.Agents.OAuthIPRatePerMinute, Burst: cfg.Agents.OAuthIPRateBurst}
	gov.TrustProxy = cfg.TrustProxy
	handler := mcp.New(authn, st, registry, pipe, log)
	handler.SetResourceMetadata(cfg.Agents.PublicURL + "/.well-known/oauth-protected-resource/mcp")
	handler.SetWebURL(cfg.Oversight.WebURL)
	gov.MCP = http.Handler(handler)
	gov.StaticMCP = handler.StaticKeys()
	log.Info("governed tool path ready", "tools", registry.Names(), "agent_kid", key.KeyID(),
		"rate_per_minute", cfg.RateLimitPerMinute, "burst", cfg.RateLimitBurst,
		"agent_rate_per_minute", cfg.AgentRatePerMinute, "agent_burst", cfg.AgentRateBurst, "approval_ttl", cfg.ApprovalTTL)
	return gov, func() { activity.Wait(); _ = rdb.Close() }, nil
}

// upstreams is the service for workspaces' own MCP servers, nil when switched
// off. startOversight starts its syncs.
func upstreams(cfg config.Config, st *store.Store, log *slog.Logger) (*upstream.Service, error) {
	u := cfg.Upstreams
	if !u.Enabled {
		log.Warn("workspaces' MCP servers are switched off (UPSTREAMS_ENABLED=0)")
		return nil, nil
	}
	box, err := secrets.FromEnv(cfg.SecretsKey, cfg.Dev)
	if err != nil {
		return nil, err
	}
	if box == nil {
		log.Warn("MCP servers that need a credential are refused: CONDUIT_SECRETS_KEY is not set")
	}
	log.Info("MCP servers ready", "sync_every", u.SyncInterval, "private_ranges", len(u.Private), "any_address", cfg.Dev)
	return upstream.New(st.Pool(), box, upstream.Options{
		WebURL:  cfg.Oversight.WebURL,
		Guard:   netguard.Policy{Private: u.Private, AllowAll: cfg.Dev},
		Version: mcp.Version, CallTimeout: u.CallTimeout, Interval: u.SyncInterval, MaxServers: u.MaxServers,
	}, log), nil
}
