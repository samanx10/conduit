// Command gateway is Conduit's request path: the admin API today, the MCP
// server and the eight-stage pipeline as they land.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/samanx10/conduit/gateway/internal/answer"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/config"
	"github.com/samanx10/conduit/gateway/internal/embed"
	"github.com/samanx10/conduit/gateway/internal/obs"
	"github.com/samanx10/conduit/gateway/internal/ratelimit"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/secrets"
	"github.com/samanx10/conduit/gateway/internal/server"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/upload"
)

func main() {
	// Lines logged with a request's context carry its id, tenant and agent (obs).
	log := slog.New(obs.NewLogHandler(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel()})))
	if err := run(log); err != nil {
		log.Error("fatal", "error", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	// Without CONDUIT_DEV=1, every setting that has a laptop default must be
	// set explicitly; the error names all of the missing ones at once.
	if err := config.CheckRequired(); err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log.Info("config", cfg.Summary()...)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.NewWithOptions(ctx, cfg.DatabaseURL, store.Options{
		MaxConns:          cfg.DB.MaxConns,
		MinIdleConns:      cfg.DB.MinIdleConns,
		MaxConnIdleTime:   cfg.DB.MaxConnIdleTime,
		MaxConnLifetime:   cfg.DB.MaxConnLifetime,
		HealthCheckPeriod: cfg.DB.HealthCheckPeriod,
		StatementTimeout:  cfg.DB.StatementTimeout,
		LockTimeout:       cfg.DB.LockTimeout,
	})
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	defer st.Close()

	if err := checkContract(ctx, st, cfg); err != nil {
		return err
	}
	if err := checkRole(ctx, st, cfg, log); err != nil {
		return err
	}

	// The web app's keys load in the background: the gateway starts and
	// serves agents even while the web app is down (people's requests answer
	// 503 until the keys load, and /readyz says so).
	keys, err := auth.NewRemoteKeySet(ctx, cfg.AuthJWKSURL, log)
	if err != nil {
		return fmt.Errorf("jwks: %w", err)
	}
	verifier := auth.NewHumanVerifier(keys, cfg.AuthIssuer, cfg.AuthAudience, cfg.TenantClaim)
	repo, deps, spaces, err := retrievalDeps(st, cfg, log)
	if err != nil {
		return err
	}
	if err := checkEmbeddings(ctx, st, spaces, cfg, log); err != nil {
		return err
	}
	rdb, err := uploadLimits(&deps, cfg, log)
	if err != nil {
		return err
	}
	defer func() { _ = rdb.Close() }()

	api := server.New(st, verifier, repo, log, cfg.CORSOrigins).WithRetrieval(deps).
		WithWorkspace(server.WorkspaceDeps{UploadPerHour: cfg.UploadPerHour, MaxAgents: cfg.Agents.MaxAgents}).
		WithMetrics(cfg.MetricsToken, cfg.Dev).
		WithEmbeddings(embeddingSettings(st, spaces, cfg))
	// Rate limits and uploads fail closed without Redis, so it is part of
	// being ready; one PING per 2 s however often the probe asks.
	api.AddReadyCheck("redis", server.CachedCheck(2*time.Second, func(ctx context.Context) error {
		err := rdb.Ping(ctx).Err()
		if err != nil {
			obs.DependencyErrors.Inc("redis", "ping")
		}
		return err
	}))
	if cfg.Embeddings.EmbedderURL != "" {
		api.AddReadyCheck("embedder", server.CachedCheck(5*time.Second, embedderReady(st, spaces)))
	}
	gov, closeGov, err := governance(ctx, cfg, st, repo, log)
	if err != nil {
		return err
	}
	defer closeGov()
	api.SetGovernance(gov)
	if err := startOversight(ctx, cfg, st, api, gov, log); err != nil {
		return err
	}
	// Stored objects of deleted documents whose first delete failed.
	go api.SweepStorageDeletions(ctx, time.Minute)

	// Whole-request limits so a slow client can't hold a connection forever.
	// 2 min covers a 20 MB upload on a slow link; /oauth/token sets a tighter
	// read deadline of its own.
	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           api.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       2 * time.Minute,
		WriteTimeout:      2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		IdleTimeout:       60 * time.Second,
	}

	errs := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.Addr, "embedder_url_set", cfg.Embeddings.EmbedderURL != "")
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs <- err
		}
	}()

	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
	}

	// Let in-flight calls finish: an agent's tool call should not die because
	// a rolling deploy moved traffic to a new instance.
	// 40 s is longer than approvals' 30 s execute timeout, so an approved call
	// that is running gets to finish and write its audit row.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	log.Info("shutting down")
	if err := srv.Shutdown(shutdownCtx); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			// Some connections outlived the grace period; that is a slow
			// client, not a failed deploy.
			log.Warn("shutdown grace period over; closing remaining connections", "error", err)
			return nil
		}
		return err
	}
	return nil
}

// checkContract refuses to start when the gateway's idea of the schema
// disagrees with the database's. A query embedded by a different model than the
// corpus returns plausible nonsense and no error, which is the worst kind of
// bug; this turns it into a failed deploy. Which model a tenant uses is in
// embedding_spaces now (ADR-009); checkEmbeddings checks the running ones.
func checkContract(ctx context.Context, st *store.Store, cfg config.Config) error {
	// EMBEDDING_MODEL and EMBEDDING_DIM are deprecated: a space row names the
	// model, and every space is 768 wide (chunk_embeddings is halfvec(768)).
	if cfg.EmbeddingModel != embed.HashingModel {
		return fmt.Errorf("EMBEDDING_MODEL=%q is no longer read: a workspace's model is its embedding space (embedding_spaces, ADR-009); unset EMBEDDING_MODEL and see EMBEDDER_URL", cfg.EmbeddingModel)
	}
	if cfg.EmbeddingDim != embed.Width {
		return fmt.Errorf("EMBEDDING_DIM=%d: every embedding space is %d wide (unset EMBEDDING_DIM)", cfg.EmbeddingDim, embed.Width)
	}
	// chunks.tsv is GENERATED with a literal 'english' config (db/migrations);
	// any other query config stems differently from the index and misses.
	if cfg.TextSearchConfig != "english" {
		return fmt.Errorf("TEXT_SEARCH_CONFIG is %q but chunks.tsv is built with 'english' (change the migration first)", cfg.TextSearchConfig)
	}
	settings, err := st.Settings(ctx)
	if err != nil {
		return err
	}
	if settings.TextSearchConfig != cfg.TextSearchConfig {
		return fmt.Errorf("text search config mismatch: database has %q, gateway configured for %q", settings.TextSearchConfig, cfg.TextSearchConfig)
	}
	return nil
}

// checkEmbeddings looks at every embedding space a tenant searches (or is
// moving to). A local space needs EMBEDDER_URL: without it the instance
// default refuses to start, and any other local space warns. Each local
// space's sidecar is asked for the canary vector and compared with the
// fingerprint the worker stored: different vectors mean a different model or
// revision behind EMBEDDER_URL, so the gateway refuses to start; no answer
// means the sidecar is down, so the gateway starts degraded (keyword-only
// search in those spaces) and says so.
func checkEmbeddings(ctx context.Context, st *store.Store, res *embed.DBResolver, cfg config.Config, log *slog.Logger) error {
	spaces, err := res.Spaces(ctx)
	if err != nil {
		return err
	}
	def, err := embed.TenantSpaceIDs(ctx, st.Pool(), "")
	if err != nil {
		return err
	}
	used, err := embed.SpacesInUse(ctx, st.Pool())
	if err != nil {
		return err
	}
	log.Info("embedding spaces", "default", spaces[def.Active].Name, "in_use", len(used),
		"byok_allowed", cfg.Embeddings.AllowBYOK)
	for _, id := range used {
		space, ok := spaces[id]
		if !ok {
			return fmt.Errorf("a tenant uses embedding space %d, which is not in embedding_spaces", id)
		}
		if space.Provider != embed.ProviderLocal {
			continue
		}
		if cfg.Embeddings.EmbedderURL == "" {
			if id == def.Active {
				return fmt.Errorf("the default embedding space %s runs on the local embedder: set EMBEDDER_URL (docker compose: http://embedder:8090), or make hashing-v1 the default (migrate set-default-space hashing-v1)", space.Name)
			}
			log.Warn("EMBEDDER_URL is not set: tenants on this space search keyword-only", "space", space.Name)
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := res.CheckLocal(cctx, space)
		cancel()
		switch {
		case errors.Is(err, embed.ErrFingerprint):
			return err
		case err != nil:
			log.Warn("embedder unreachable: tenants on this space search keyword-only until it answers", "space", space.Name, "error", err)
		case space.Fingerprint == nil:
			log.Info("embedder answers; no fingerprint stored yet (the worker stores it on first ingest)", "space", space.Name)
		default:
			log.Info("embedder answers with the stored fingerprint", "space", space.Name)
		}
	}
	return nil
}

// checkRole refuses to start as a superuser or the owner of the tables, which
// can switch off the append-only audit log and the approval status machine
// (audit finding CD-013). A deployment that forgot to switch to its runtime
// login then fails to deploy instead of quietly losing those guarantees. With
// CONDUIT_DEV=1 it only warns, so `go run` against the compose superuser still
// works on a laptop.
func checkRole(ctx context.Context, st *store.Store, cfg config.Config, log *slog.Logger) error {
	why, err := st.Privileged(ctx)
	if err != nil || why == "" {
		return err
	}
	if cfg.Dev {
		log.Warn("INSECURE: the gateway connects as a role that can switch off the audit log's triggers (CONDUIT_DEV=1); use conduit_gateway_login outside a laptop", "role", why)
		return nil
	}
	return fmt.Errorf("database role: %s, so the audit log's append-only triggers do not bind it; connect as the runtime login (conduit_gateway_login, docs/DEPLOYMENT.md), or set CONDUIT_DEV=1 on a laptop", why)
}

// retrievalDeps wires hybrid retrieval, uploads, cited answers and BYOK keys.
func retrievalDeps(st *store.Store, cfg config.Config, log *slog.Logger) (*retrieval.Repository, server.RetrievalDeps, *embed.DBResolver, error) {
	reranker, err := retrieval.NewReranker(cfg.Reranker)
	if err != nil {
		return nil, server.RetrievalDeps{}, nil, err
	}
	box, err := secrets.FromEnv(cfg.SecretsKey, cfg.Dev)
	if err != nil {
		return nil, server.RetrievalDeps{}, nil, err
	}
	spaces := embeddingSpaces(st, cfg, box)
	repo := retrieval.NewRepository(st.Pool(), embed.NewHashing(embed.Width),
		retrieval.WithSpaces(spaces),
		retrieval.WithEFSearch(cfg.Embeddings.EFSearch),
		retrieval.WithLogger(log),
		retrieval.WithDegradedHook(func() {
			spaces.NoteDegraded()
			obs.SearchDegraded.Inc()
		}),
		retrieval.WithTextSearchConfig(cfg.TextSearchConfig),
		retrieval.WithRRFK(cfg.RRFK),
		retrieval.WithReranker(reranker))

	storage, err := newStorage(cfg, log)
	if err != nil {
		return nil, server.RetrievalDeps{}, nil, err
	}
	trigger, err := upload.NewTrigger(cfg.IngestTrigger)
	if err != nil {
		return nil, server.RetrievalDeps{}, nil, err
	}
	switch {
	case box == nil:
		log.Warn("BYOK disabled: CONDUIT_SECRETS_KEY is not set, answers use the offline fake model")
	case box.Insecure:
		log.Warn("INSECURE: provider keys are sealed with the built-in development key (CONDUIT_DEV=1); never use this outside a laptop")
	}
	keys := answer.NewKeyStore(st.Pool(), box)
	keys.AllowHTTP = cfg.Dev
	keys.AnthropicBaseURL = cfg.AnthropicBaseURL
	keys.AnthropicModel = cfg.AnthropicModel
	keys.OpenAIModel = cfg.OpenAIModel
	keys.GeminiBaseURL = cfg.GeminiBaseURL
	keys.GeminiModel = cfg.GeminiModel

	return repo, server.RetrievalDeps{
		Storage:        storage,
		Trigger:        trigger,
		MaxUploadBytes: cfg.MaxUploadBytes,
		Answers:        answer.NewService(repo, keys, cfg.AnswerMinScore),
		Keys:           keys,
	}, spaces, nil
}

// embeddingSettings is the workspace's embeddings page behind
// /v1/settings/embeddings.
func embeddingSettings(st *store.Store, spaces *embed.DBResolver, cfg config.Config) *embed.Settings {
	keys, _ := spaces.BYOK.(*embed.Keys)
	return embed.NewSettings(st.Pool(), spaces, keys, cfg.Embeddings.EmbedderURL != "", cfg.Embeddings.AllowBYOK)
}

// embeddingSpaces builds the resolver that gives every search its tenant's
// space: the local sidecar at EMBEDDER_URL (one pooled client, the space's
// pinned model per call) and, unless ALLOW_BYOK_EMBEDDINGS=false, each
// workspace's own provider with its sealed key.
func embeddingSpaces(st *store.Store, cfg config.Config, box *secrets.Box) *embed.DBResolver {
	res := embed.NewDBResolver(st.Pool())
	res.Cache = embed.NewCache(cfg.Embeddings.CacheSize)
	if cfg.Embeddings.EmbedderURL != "" {
		res.Local = embed.OpenAI{BaseURL: cfg.Embeddings.EmbedderURL, Timeout: cfg.Embeddings.QueryTimeout, HTTP: embed.LocalHTTP}
	}
	res.AllowBYOK = cfg.Embeddings.AllowBYOK
	if box != nil {
		res.BYOK = embed.NewKeys(st.Pool(), box, cfg.Dev, cfg.Embeddings.BYOKTimeout)
	}
	return res
}

// uploadLimits sets the per-tenant quota and the per-user upload rate. The
// rate is GCRA in Redis like stage 5, on its own client so the governance
// wiring stays separate (and works without an agent signing key). If Redis
// is down, uploads fail closed like tool calls. Burst equals the hourly rate:
// a person can drop a folder of files at once, then the allowance refills
// over the hour.
func uploadLimits(deps *server.RetrievalDeps, cfg config.Config, log *slog.Logger) (*redis.Client, error) {
	deps.Quota = store.Quota{MaxDocuments: cfg.TenantMaxDocs, MaxBytes: cfg.TenantMaxBytes}
	deps.UploadLimit = ratelimit.Limit{PerMinute: cfg.UploadPerHour, Burst: cfg.UploadPerHour, Period: time.Hour}
	opts, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		return nil, fmt.Errorf("REDIS_URL: %w", err)
	}
	rdb := redis.NewClient(opts)
	deps.UploadLimiter = ratelimit.NewRedis(rdb)
	log.Info("uploads", "tenant_max_documents", cfg.TenantMaxDocs, "tenant_max_bytes", cfg.TenantMaxBytes,
		"upload_rate_per_hour", cfg.UploadPerHour)
	return rdb, nil
}

// logLevel is LOG_LEVEL (debug, info, warn, error), info by default.
func logLevel() slog.Level {
	var l slog.Level
	if err := l.UnmarshalText([]byte(os.Getenv("LOG_LEVEL"))); err != nil {
		return slog.LevelInfo
	}
	return l
}

// newStorage picks where uploaded bytes live: a local directory (default; the
// worker must see the same path) or any S3-compatible bucket.
func newStorage(cfg config.Config, log *slog.Logger) (upload.Storage, error) {
	if cfg.Storage != "s3" {
		st, err := upload.NewLocalStorage(cfg.UploadDir)
		if err == nil {
			log.Info("uploads", "storage", "local", "dir", st.Dir)
		}
		return st, err
	}
	st, err := upload.NewS3Storage(upload.S3Config{
		Endpoint:  cfg.S3.Endpoint,
		Region:    cfg.S3.Region,
		Bucket:    cfg.S3.Bucket,
		Prefix:    cfg.S3.Prefix,
		PathStyle: cfg.S3.PathStyle,
		Creds: upload.Credentials{
			AccessKeyID:     cfg.S3.AccessKeyID,
			SecretAccessKey: cfg.S3.SecretKey,
			SessionToken:    cfg.S3.SessionToken,
		},
	})
	if err != nil {
		return nil, err
	}
	log.Info("uploads", "storage", st.Describe())
	return st, nil
}

// embedderReady asks the sidecar for the canary vector of every local space
// a tenant uses. Unreachable is degraded, not unready: search in those
// spaces runs keyword-only and every other request is unaffected. A
// different vector than the stored fingerprint means another model behind
// EMBEDDER_URL, which would return plausible nonsense: that is unready.
func embedderReady(st *store.Store, res *embed.DBResolver) server.ReadyCheck {
	return func(ctx context.Context) error {
		spaces, err := res.Spaces(ctx)
		if err != nil {
			return err
		}
		used, err := embed.SpacesInUse(ctx, st.Pool())
		if err != nil {
			return err
		}
		for _, id := range used {
			space, ok := spaces[id]
			if !ok || space.Provider != embed.ProviderLocal {
				continue
			}
			switch err := res.CheckLocal(ctx, space); {
			case errors.Is(err, embed.ErrUnavailable):
				return fmt.Errorf("%w: %w", server.ErrDegraded, err)
			case err != nil:
				return err
			}
		}
		return nil
	}
}
