package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
)

// Signing the CLI in from a browser (Phase 11, C3; migration 00240).

// CLILogin is a sign-in waiting for a person, as its page shows it.
type CLILogin struct {
	ClientName string    `json:"client_name"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// Why a device code got no key.
var (
	ErrLoginPending = errors.New("not approved yet")
	ErrLoginSlow    = errors.New("polled too soon")
	ErrLoginDenied  = errors.New("sign-in refused")
	// ErrLoginGone is an unknown, expired or already collected code.
	ErrLoginGone = errors.New("sign-in expired")
)

// pollGap is the least time between two polls of one device code.
const pollGap = 2 * time.Second

// CreateCLILogin stores a pending sign-in. ErrConflict if userCode is taken.
func (s *Store) CreateCLILogin(ctx context.Context, deviceHash, userCode, clientName string, ttl time.Duration) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM cli_logins WHERE expires_at < now()`); err != nil {
		return fmt.Errorf("sweep cli logins: %w", err)
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO cli_logins (device_hash, user_code, client_name, expires_at)
		VALUES ($1, $2, $3, now() + make_interval(secs => $4))`, deviceHash, userCode, clientName, ttl.Seconds())
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrConflict
	}
	return err
}

// PendingCLILogin is the sign-in a person is asked about. ErrNotFound once it
// is decided or expired.
func (s *Store) PendingCLILogin(ctx context.Context, userCode string) (CLILogin, error) {
	var l CLILogin
	err := s.pool.QueryRow(ctx, `
		SELECT client_name, status, created_at, expires_at FROM cli_logins
		WHERE user_code = $1 AND status = 'pending' AND expires_at > now()`, userCode).
		Scan(&l.ClientName, &l.Status, &l.CreatedAt, &l.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return l, ErrNotFound
	}
	return l, err
}

// DecideCLILogin approves a pending sign-in into tenant, or refuses it.
func (s *Store) DecideCLILogin(ctx context.Context, tenant, userCode string, approve bool, by adminlog.Actor) error {
	if tenant == "" {
		return ErrNoTenant
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if err := ensureTenant(ctx, tx, tenant); err != nil {
		return err
	}
	status, action := "denied", adminlog.CLILoginDeny
	if approve {
		status, action = "approved", adminlog.CLILoginApprove
	}
	var client string
	err = tx.QueryRow(ctx, `
		UPDATE cli_logins SET status = $2, tenant_id = $3, approver = $4, approver_name = $5
		WHERE user_code = $1 AND status = 'pending' AND expires_at > now()
		RETURNING client_name`, userCode, status, tenant, by.ID, by.Name).Scan(&client)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("decide cli login: %w", err)
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, action, adminlog.TargetAPIKey, userCode,
		map[string]any{"client_name": client})); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ClaimCLILogin trades an approved device code for an API key, once. mint
// gives the key's id, secret hash and last four characters; it runs only for
// an approved code, inside the transaction that marks the code used.
func (s *Store) ClaimCLILogin(ctx context.Context, deviceHash string, ttl time.Duration,
	mint func() (id, secretHash, last4 string, err error)) (APIKey, string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return APIKey{}, "", err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	var status string
	var tenant, approver, approverName, client *string
	var polled *time.Time
	var now time.Time
	err = tx.QueryRow(ctx, `
		SELECT status, tenant_id, approver, approver_name, client_name, last_polled_at, clock_timestamp() FROM cli_logins
		WHERE device_hash = $1 AND expires_at > now() FOR UPDATE`, deviceHash).
		Scan(&status, &tenant, &approver, &approverName, &client, &polled, &now)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return APIKey{}, "", ErrLoginGone
	case err != nil:
		return APIKey{}, "", fmt.Errorf("claim cli login: %w", err)
	case status == "denied":
		return APIKey{}, "", ErrLoginDenied
	case status == "claimed":
		return APIKey{}, "", ErrLoginGone
	case status == "pending":
		wait := ErrLoginPending
		if polled != nil && now.Sub(*polled) < pollGap {
			wait = ErrLoginSlow
		}
		if _, err := tx.Exec(ctx, `UPDATE cli_logins SET last_polled_at = clock_timestamp() WHERE device_hash = $1`, deviceHash); err != nil {
			return APIKey{}, "", err
		}
		if err := tx.Commit(ctx); err != nil {
			return APIKey{}, "", err
		}
		return APIKey{}, "", wait
	}

	if _, err := tx.Exec(ctx, `UPDATE cli_logins SET status = 'claimed' WHERE device_hash = $1`, deviceHash); err != nil {
		return APIKey{}, "", err
	}
	// Expired CLI keys would otherwise fill the workspace's key limit.
	if _, err := tx.Exec(ctx, `UPDATE admin_api_keys SET revoked_at = now()
		WHERE tenant_id = $1 AND origin = 'cli' AND revoked_at IS NULL AND expires_at < now()`, *tenant); err != nil {
		return APIKey{}, "", err
	}
	var live int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM admin_api_keys WHERE tenant_id = $1 AND revoked_at IS NULL`, *tenant).Scan(&live); err != nil {
		return APIKey{}, "", err
	}
	if live >= MaxAPIKeys {
		return APIKey{}, "", ErrConflict
	}
	id, hash, last4, err := mint()
	if err != nil {
		return APIKey{}, "", err
	}
	name := "conduit CLI on " + *client
	k, err := scanAPIKey(tx.QueryRow(ctx, `
		INSERT INTO admin_api_keys (id, tenant_id, name, scope, secret_hash, last4, created_by, expires_at, origin)
		VALUES ($1, $2, $3, 'admin', $4, $5, $6, now() + make_interval(secs => $7), 'cli')
		RETURNING `+apiKeyColumns, id, *tenant, name, hash, last4, *approver, ttl.Seconds()))
	if err != nil {
		return APIKey{}, "", fmt.Errorf("cli key: %w", err)
	}
	by := adminlog.Actor{ID: *approver}
	if approverName != nil {
		by.Name = *approverName
	}
	if err := adminlog.Record(ctx, tx, by.For(*tenant, adminlog.APIKeyCreate, adminlog.TargetAPIKey, k.ID,
		map[string]any{"name": name, "scope": "admin", "origin": "cli", "last4": last4, "expires_at": k.ExpiresAt})); err != nil {
		return APIKey{}, "", err
	}
	return k, *tenant, tx.Commit(ctx)
}
