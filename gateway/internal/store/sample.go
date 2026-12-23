package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
)

// The sample directory (audit CPR-16, CBE-21): the fictional company's people
// and accounts behind lookup_user and reset_password. A workspace gets them
// only when it asks: with the sample corpus, a preset's "add sample people"
// option, or the Settings button. Rows are tagged is_sample, tool results say
// so, and ClearSampleDirectory takes them out again. Both run through
// SECURITY DEFINER functions (migration 00120), so the gateway holds no write
// access to the directory itself.

// Actions for the sample directory. They follow K2's <noun>.<verb> format;
// the change log UI (W3) labels them.
const (
	SampleDataAdd   = adminlog.SampleDataAdd
	SampleDataClear = adminlog.SampleDataClear
)

// SampleDirectory says what sample data a workspace holds.
type SampleDirectory struct {
	People   int `json:"people"`
	Accounts int `json:"accounts"`
}

func seedSample(ctx context.Context, tx pgx.Tx, tenant string, by adminlog.Actor) error {
	before, err := sampleCounts(ctx, tx, tenant)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT seed_sample_directory($1)`, tenant); err != nil {
		return fmt.Errorf("seed sample directory: %w", err)
	}
	after, err := sampleCounts(ctx, tx, tenant)
	if err != nil {
		return err
	}
	if after == before {
		return nil // the workspace already had a directory of its own, or the samples
	}
	return adminlog.Record(ctx, tx, by.For(tenant, SampleDataAdd, adminlog.TargetWorkspace, tenant,
		map[string]any{"people": after.People - before.People, "accounts": after.Accounts - before.Accounts}))
}

// sampleCounts reads the directory through the reader role, the only way the
// gateway can read it (00020). The role is reset straight after, so the rest
// of the transaction runs as the gateway again.
func sampleCounts(ctx context.Context, tx pgx.Tx, tenant string) (SampleDirectory, error) {
	var out SampleDirectory
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM mock_accounts WHERE tenant_id = $1 AND is_sample`, tenant).
		Scan(&out.Accounts); err != nil {
		return out, fmt.Errorf("sample accounts: %w", err)
	}
	if _, err := tx.Exec(ctx, `SET LOCAL ROLE conduit_directory_reader`); err != nil {
		return out, fmt.Errorf("sample people: %w", err)
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM directory_users WHERE tenant_id = $1 AND is_sample`, tenant).
		Scan(&out.People); err != nil {
		return out, fmt.Errorf("sample people: %w", err)
	}
	if _, err := tx.Exec(ctx, `RESET ROLE`); err != nil {
		return out, fmt.Errorf("sample people: %w", err)
	}
	return out, nil
}

// SampleDirectoryStatus counts a workspace's sample people and accounts.
func (s *Store) SampleDirectoryStatus(ctx context.Context, tenant string) (SampleDirectory, error) {
	if tenant == "" {
		return SampleDirectory{}, ErrNoTenant
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return SampleDirectory{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return sampleCounts(ctx, tx, tenant)
}

// SeedSampleDirectory gives the workspace the sample people and accounts, if
// it has no directory of its own yet, and records sample_data.add.
func (s *Store) SeedSampleDirectory(ctx context.Context, tenant string, by adminlog.Actor) (SampleDirectory, error) {
	if tenant == "" {
		return SampleDirectory{}, ErrNoTenant
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SampleDirectory{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := seedSample(ctx, tx, tenant, by); err != nil {
		return SampleDirectory{}, err
	}
	out, err := sampleCounts(ctx, tx, tenant)
	if err != nil {
		return SampleDirectory{}, err
	}
	return out, tx.Commit(ctx)
}

// ClearSampleDirectory removes the workspace's sample people and accounts
// (rows it added itself stay) and records sample_data.clear when any went.
func (s *Store) ClearSampleDirectory(ctx context.Context, tenant string, by adminlog.Actor) (int, error) {
	if tenant == "" {
		return 0, ErrNoTenant
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var n int
	if err := tx.QueryRow(ctx, `SELECT clear_sample_directory($1)`, tenant).Scan(&n); err != nil {
		return 0, fmt.Errorf("clear sample directory: %w", err)
	}
	if n > 0 {
		if err := adminlog.Record(ctx, tx, by.For(tenant, SampleDataClear, adminlog.TargetWorkspace, tenant,
			map[string]any{"rows": n})); err != nil {
			return 0, err
		}
	}
	return n, tx.Commit(ctx)
}
