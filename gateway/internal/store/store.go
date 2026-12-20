// Package store owns the Postgres pool and the queries the gateway runs.
package store

import (
	"context"
	"fmt"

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
