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
	"github.com/samanx10/conduit/gateway/internal/ratelimit"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/secrets"
	"github.com/samanx10/conduit/gateway/internal/server"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/upload"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := run(log); err != nil {
		log.Error("fatal", "error", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.New(ctx, cfg.DatabaseURL)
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

	keys, err := auth.NewRemoteKeySet(ctx, cfg.AuthJWKSURL)
	if err != nil {
		return fmt.Errorf("jwks: %w", err)
	}
	verifier := auth.NewHumanVerifier(keys, cfg.AuthIssuer, cfg.AuthAudience, cfg.TenantClaim)
	repo, deps, err := retrievalDeps(st, cfg, log)
	if err != nil {
		return err
	}
	closeUploads, err := uploadLimits(&deps, cfg, log)
	if err != nil {
		return err
	}
	defer closeUploads()

	api := server.New(st, verifier, repo, log, cfg.CORSOrigins).WithRetrieval(deps)
	gov, closeGov, err := governance(ctx, cfg, st, repo, log)
	if err != nil {
		return err
	}
	defer closeGov()
	api.SetGovernance(gov)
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
		log.Info("listening", "addr", cfg.Addr, "embedding_model", cfg.EmbeddingModel)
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

// checkContract refuses to start when the gateway's idea of the embedding model
// disagrees with the database's. A query embedded by a different model than the
// corpus returns plausible nonsense and no error, which is the worst kind of
// bug; this turns it into a failed deploy.
func checkContract(ctx context.Context, st *store.Store, cfg config.Config) error {
	// Queries are embedded by embed.NewHashing whatever EMBEDDING_MODEL says, so
	// a database and config that agree on another model would still be wrong.
	if model := embed.NewHashing(cfg.EmbeddingDim).Model(); cfg.EmbeddingModel != model {
		return fmt.Errorf("EMBEDDING_MODEL is %q but this gateway embeds queries with %q only", cfg.EmbeddingModel, model)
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
	if settings.EmbeddingModel != cfg.EmbeddingModel {
		return fmt.Errorf("embedding model mismatch: database has %q, gateway configured for %q (re-embed the corpus or fix EMBEDDING_MODEL)",
			settings.EmbeddingModel, cfg.EmbeddingModel)
	}
	if settings.EmbeddingDim != cfg.EmbeddingDim {
		return fmt.Errorf("embedding dim mismatch: database has %d, gateway configured for %d", settings.EmbeddingDim, cfg.EmbeddingDim)
	}
	if settings.TextSearchConfig != cfg.TextSearchConfig {
		return fmt.Errorf("text search config mismatch: database has %q, gateway configured for %q", settings.TextSearchConfig, cfg.TextSearchConfig)
	}
	columnDim, err := st.EmbeddingColumnDim(ctx)
	if err != nil {
		return err
	}
	if columnDim != settings.EmbeddingDim {
		return fmt.Errorf("chunks.embedding is vector(%d) but settings says %d: the migration and the settings row disagree",
			columnDim, settings.EmbeddingDim)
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
func retrievalDeps(st *store.Store, cfg config.Config, log *slog.Logger) (*retrieval.Repository, server.RetrievalDeps, error) {
	reranker, err := retrieval.NewReranker(cfg.Reranker)
	if err != nil {
		return nil, server.RetrievalDeps{}, err
	}
	repo := retrieval.NewRepository(st.Pool(), embed.NewHashing(cfg.EmbeddingDim),
		retrieval.WithTextSearchConfig(cfg.TextSearchConfig),
		retrieval.WithRRFK(cfg.RRFK),
		retrieval.WithReranker(reranker))

	storage, err := newStorage(cfg, log)
	if err != nil {
		return nil, server.RetrievalDeps{}, err
	}
	trigger, err := upload.NewTrigger(cfg.IngestTrigger)
	if err != nil {
		return nil, server.RetrievalDeps{}, err
	}
	box, err := secrets.FromEnv(cfg.SecretsKey, cfg.Dev)
	if err != nil {
		return nil, server.RetrievalDeps{}, err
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
	}, nil
}

// uploadLimits sets the per-tenant quota and the per-user upload rate. The
// rate is GCRA in Redis like stage 5, on its own client so the governance
// wiring stays separate (and works without an agent signing key). If Redis
// is down, uploads fail closed like tool calls. Burst equals the hourly rate:
// a person can drop a folder of files at once, then the allowance refills
// over the hour.
func uploadLimits(deps *server.RetrievalDeps, cfg config.Config, log *slog.Logger) (func(), error) {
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
	return func() { _ = rdb.Close() }, nil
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
