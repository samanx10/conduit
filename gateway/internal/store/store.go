// Package store owns the Postgres pool and the queries the gateway runs.
package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct{ pool *pgxpool.Pool }

func New(ctx context.Context, databaseURL string) (*Store, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping: %w", err)
	}
	return &Store{pool: pool}, nil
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
