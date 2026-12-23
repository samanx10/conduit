// Package store owns the Postgres pool and the queries the gateway runs.
package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/samanx10/conduit/gateway/internal/obs"
)

type Store struct{ pool *pgxpool.Pool }

// Options size the pool and bound every statement (DB_* in config). A
// statement that runs past StatementTimeout, or waits on a lock past
// LockTimeout, fails instead of holding a connection and the request with it.
// Work that is known to take longer lifts them for its own transaction
// (allowSlow).
type Options struct {
	MaxConns          int32
	MinIdleConns      int32
	MaxConnIdleTime   time.Duration
	MaxConnLifetime   time.Duration
	HealthCheckPeriod time.Duration
	StatementTimeout  time.Duration // 0: the server's default
	LockTimeout       time.Duration // 0: the server's default
}

// DefaultOptions: 20 connections, 5 s per statement, 2 s per lock wait.
func DefaultOptions() Options {
	return Options{
		MaxConns:          20,
		MinIdleConns:      2,
		MaxConnIdleTime:   5 * time.Minute,
		MaxConnLifetime:   time.Hour,
		HealthCheckPeriod: 30 * time.Second,
		StatementTimeout:  5 * time.Second,
		LockTimeout:       2 * time.Second,
	}
}

// New opens a pool with DefaultOptions.
func New(ctx context.Context, databaseURL string) (*Store, error) {
	return NewWithOptions(ctx, databaseURL, DefaultOptions())
}

func NewWithOptions(ctx context.Context, databaseURL string, o Options) (*Store, error) {
	cfg, err := PoolConfig(databaseURL, o)
	if err != nil {
		return nil, fmt.Errorf("pool: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping: %w", err)
	}
	return &Store{pool: pool}, nil
}

// PoolConfig is the pool New opens. Timeouts are set on each new connection
// (AfterConnect), unless the URL already sets them (?statement_timeout=...),
// which wins.
func PoolConfig(databaseURL string, o Options) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	if o.MaxConns > 0 {
		cfg.MaxConns = o.MaxConns
	}
	if o.MinIdleConns > 0 {
		cfg.MinIdleConns = min(o.MinIdleConns, cfg.MaxConns)
	}
	if o.MaxConnIdleTime > 0 {
		cfg.MaxConnIdleTime = o.MaxConnIdleTime
	}
	if o.MaxConnLifetime > 0 {
		cfg.MaxConnLifetime = o.MaxConnLifetime
	}
	if o.HealthCheckPeriod > 0 {
		cfg.HealthCheckPeriod = o.HealthCheckPeriod
	}
	statement, lock := "", ""
	if _, set := cfg.ConnConfig.RuntimeParams["statement_timeout"]; !set && o.StatementTimeout > 0 {
		statement = millis(o.StatementTimeout)
	}
	if _, set := cfg.ConnConfig.RuntimeParams["lock_timeout"]; !set && o.LockTimeout > 0 {
		lock = millis(o.LockTimeout)
	}
	if statement != "" || lock != "" {
		cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			// set_config with an empty name is an error, so each is separate.
			if statement != "" {
				if _, err := conn.Exec(ctx, `SELECT set_config('statement_timeout', $1, false)`, statement); err != nil {
					return fmt.Errorf("set statement_timeout: %w", err)
				}
			}
			if lock != "" {
				if _, err := conn.Exec(ctx, `SELECT set_config('lock_timeout', $1, false)`, lock); err != nil {
					return fmt.Errorf("set lock_timeout: %w", err)
				}
			}
			return nil
		}
	}
	cfg.ConnConfig.Tracer = errorTracer{}
	return cfg, nil
}

func millis(d time.Duration) string { return strconv.FormatInt(d.Milliseconds(), 10) }

// allowSlow lifts the statement and lock timeouts for the rest of tx, for
// work that is known to be long (closing a workspace deletes all of its
// documents) or to wait on the ingest worker's short write transactions.
func allowSlow(ctx context.Context, tx pgx.Tx, statement, lock time.Duration) error {
	_, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true), set_config('lock_timeout', $2, true)`,
		millis(statement), millis(lock))
	return err
}

// errorTracer counts failed queries and connection attempts
// (conduit_dependency_errors_total{dependency="database"}).
type errorTracer struct{}

func (errorTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (errorTracer) TraceQueryEnd(_ context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	if d.Err != nil {
		obs.DependencyErrors.Inc("database", dbErrorKind(d.Err))
	}
}

func (errorTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return ctx
}

func (errorTracer) TraceAcquireEnd(_ context.Context, _ *pgxpool.Pool, d pgxpool.TraceAcquireEndData) {
	if d.Err != nil {
		obs.DependencyErrors.Inc("database", dbErrorKind(d.Err))
	}
}

// dbErrorKind is a bounded label: the SQLSTATE class ("23" integrity, "40"
// serialization, "55" lock not available, "57" statement timeout or
// shutdown), or what kind of failure it was without one.
func dbErrorKind(err error) string {
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr) && len(pgErr.Code) >= 2:
		return "sqlstate_" + pgErr.Code[:2]
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	return "connection"
}

func (s *Store) Pool() *pgxpool.Pool { return s.pool }
func (s *Store) Close()              { s.pool.Close() }

func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Settings are the cross-language contract: the ingest worker embeds chunks
// with this model and indexes them with this text-search config, and the
// gateway must use exactly the same ones at query time.
type Settings struct {
	EmbeddingModel   string
	EmbeddingDim     int
	TextSearchConfig string
}

func (s *Store) Settings(ctx context.Context) (Settings, error) {
	var out Settings
	err := s.pool.QueryRow(ctx,
		`SELECT embedding_model, embedding_dim, text_search_config FROM settings`,
	).Scan(&out.EmbeddingModel, &out.EmbeddingDim, &out.TextSearchConfig)
	if err != nil {
		return Settings{}, fmt.Errorf("read settings: %w", err)
	}
	return out, nil
}

// EmbeddingColumnDim reads the declared width of chunks.embedding from the
// catalog. The settings row says what the worker *should* produce; this says
// what the table can actually hold. They are written by the same migration, so
// a mismatch means someone edited one without the other.
func (s *Store) EmbeddingColumnDim(ctx context.Context) (int, error) {
	var typmod int
	err := s.pool.QueryRow(ctx, `
		SELECT a.atttypmod
		FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid
		WHERE c.relname = 'chunks' AND a.attname = 'embedding'`,
	).Scan(&typmod)
	if err != nil {
		return 0, fmt.Errorf("read embedding column: %w", err)
	}
	return typmod, nil
}

// Privileged says why the connected role could switch off the database's own
// guards (the append-only audit_events triggers, the tool_calls status
// machine): it is a superuser, or it owns, or can become the owner of, tables
// in public. Either can DISABLE TRIGGER, SET session_replication_role or
// TRUNCATE. Empty means a runtime role (migration 00100).
func (s *Store) Privileged(ctx context.Context) (string, error) {
	var role string
	var super bool
	var owned []string
	err := s.pool.QueryRow(ctx, `
		SELECT r.rolname, r.rolsuper,
			COALESCE((SELECT array_agg(c.relname::text ORDER BY c.relname)
				FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
					AND pg_has_role(r.oid, c.relowner, 'MEMBER')), '{}')
		FROM pg_roles r WHERE r.rolname = current_user`,
	).Scan(&role, &super, &owned)
	if err != nil {
		return "", fmt.Errorf("read database role: %w", err)
	}
	switch {
	case super:
		return fmt.Sprintf("%s is a superuser", role), nil
	case len(owned) > 0:
		return fmt.Sprintf("%s owns %s", role, strings.Join(owned, ", ")), nil
	}
	return "", nil
}
