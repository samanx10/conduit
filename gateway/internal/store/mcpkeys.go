package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
)

// Per-agent MCP keys (ADR-010). The key itself is minted by auth.NewMCPKey;
// this file stores its hash and answers stage 1's lookup.

// MaxMCPKeysPerAgent caps an agent's keys that are neither revoked nor expired.
const MaxMCPKeysPerAgent = 10

// ErrKeyLimit is a create over MaxMCPKeysPerAgent.
var ErrKeyLimit = errors.New("mcp key limit reached")

// MCPKey is a key as the admin API lists it: never the secret or its hash.
type MCPKey struct {
	ID         string     `json:"id"`
	AgentID    string     `json:"agent_id"`
	Name       string     `json:"name"`
	Last4      string     `json:"last4"`
	CreatedBy  string     `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
}

const mcpKeyColumns = `id, agent_id, name, last4, created_by, created_at, expires_at, last_used_at, revoked_at`

func scanMCPKey(row pgx.Row) (MCPKey, error) {
	var k MCPKey
	err := row.Scan(&k.ID, &k.AgentID, &k.Name, &k.Last4, &k.CreatedBy, &k.CreatedAt, &k.ExpiresAt, &k.LastUsedAt, &k.RevokedAt)
	return k, err
}

// NewMCPKeyRow is what CreateMCPKey stores. ID and Hash come from auth.NewMCPKey.
type NewMCPKeyRow struct {
	ID        string
	Name      string
	Hash      string
	Last4     string
	ExpiresAt time.Time
}

// CreateMCPKey stores a key for an active agent of the tenant and writes
// agent.mcp_key.create. ErrNotFound for no such agent, ErrAgentRevoked for a
// revoked one, ErrKeyLimit past the cap.
func (s *Store) CreateMCPKey(ctx context.Context, tenant, agentID string, in NewMCPKeyRow, by adminlog.Actor) (MCPKey, error) {
	if tenant == "" {
		return MCPKey{}, ErrNoTenant
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return MCPKey{}, fmt.Errorf("create mcp key: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	k, err := s.CreateMCPKeyTx(ctx, tx, tenant, agentID, in, by)
	if err != nil {
		return MCPKey{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return MCPKey{}, fmt.Errorf("create mcp key: %w", err)
	}
	return k, nil
}

// CreateMCPKeyTx is CreateMCPKey inside the caller's transaction.
func (s *Store) CreateMCPKeyTx(ctx context.Context, tx pgx.Tx, tenant, agentID string, in NewMCPKeyRow, by adminlog.Actor) (MCPKey, error) {
	active, err := lockAgent(ctx, tx, tenant, agentID)
	if err != nil {
		return MCPKey{}, err
	}
	if !active {
		return MCPKey{}, ErrAgentRevoked
	}
	var n int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM agent_mcp_keys
		WHERE tenant_id = $1 AND agent_id = $2::uuid AND revoked_at IS NULL AND expires_at > now()`,
		tenant, agentID).Scan(&n); err != nil {
		return MCPKey{}, err
	}
	if n >= MaxMCPKeysPerAgent {
		return MCPKey{}, ErrKeyLimit
	}
	k, err := scanMCPKey(tx.QueryRow(ctx, `
		INSERT INTO agent_mcp_keys (id, tenant_id, agent_id, name, secret_hash, last4, created_by, expires_at)
		VALUES ($1::uuid, $2, $3::uuid, $4, $5, $6, $7, $8)
		RETURNING `+mcpKeyColumns, in.ID, tenant, agentID, in.Name, in.Hash, in.Last4, by.ID, in.ExpiresAt))
	if err != nil {
		return MCPKey{}, fmt.Errorf("create mcp key: %w", err)
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.AgentMCPCreate, adminlog.TargetAgent, agentID,
		map[string]any{"key_id": k.ID, "name": k.Name, "last4": k.Last4, "expires_at": k.ExpiresAt.UTC().Format(time.RFC3339)})); err != nil {
		return MCPKey{}, err
	}
	return k, nil
}

// MCPKeys lists an agent's keys, newest first. ErrNotFound when the agent is
// not in the tenant.
func (s *Store) MCPKeys(ctx context.Context, tenant, agentID string) ([]MCPKey, error) {
	if tenant == "" {
		return nil, ErrNoTenant
	}
	if !validUUID(agentID) {
		return nil, ErrNotFound
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agents WHERE id = $2::uuid AND tenant_id = $1)`,
		tenant, agentID).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `SELECT `+mcpKeyColumns+` FROM agent_mcp_keys
		WHERE tenant_id = $1 AND agent_id = $2::uuid ORDER BY created_at DESC`, tenant, agentID)
	if err != nil {
		return nil, fmt.Errorf("mcp keys: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (MCPKey, error) { return scanMCPKey(row) })
}

// RevokeMCPKey is idempotent; only the first revoke writes
// agent.mcp_key.revoke.
func (s *Store) RevokeMCPKey(ctx context.Context, tenant, agentID, keyID string, by adminlog.Actor) (MCPKey, error) {
	if tenant == "" {
		return MCPKey{}, ErrNoTenant
	}
	if !validUUID(agentID) || !validUUID(keyID) {
		return MCPKey{}, ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return MCPKey{}, fmt.Errorf("revoke mcp key: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var active bool
	err = tx.QueryRow(ctx, `
		SELECT revoked_at IS NULL FROM agent_mcp_keys
		WHERE id = $3::uuid AND tenant_id = $1 AND agent_id = $2::uuid FOR UPDATE`, tenant, agentID, keyID).Scan(&active)
	if errors.Is(err, errNoPoolRow) {
		return MCPKey{}, ErrNotFound
	}
	if err != nil {
		return MCPKey{}, err
	}
	k, err := scanMCPKey(tx.QueryRow(ctx, `
		UPDATE agent_mcp_keys SET revoked_at = COALESCE(revoked_at, now()) WHERE id = $1::uuid
		RETURNING `+mcpKeyColumns, keyID))
	if err != nil {
		return MCPKey{}, fmt.Errorf("revoke mcp key: %w", err)
	}
	if active {
		if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.AgentMCPRevoke, adminlog.TargetAgent, agentID,
			map[string]any{"key_id": k.ID, "name": k.Name, "last4": k.Last4})); err != nil {
			return MCPKey{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return MCPKey{}, fmt.Errorf("revoke mcp key: %w", err)
	}
	return k, nil
}

// MCPKeyAuth is what stage 1 needs to accept or refuse a key.
type MCPKeyAuth struct {
	KeyID        string
	AgentID      string
	Tenant       string
	SecretHash   string
	ExpiresAt    time.Time
	KeyRevoked   bool
	AgentRevoked bool
	Groups       []string
}

// MCPKeyAuth reads a key and its agent in one round trip. ErrNotFound for an
// unknown id. Expiry and revocation are the caller's to check.
func (s *Store) MCPKeyAuth(ctx context.Context, id string) (MCPKeyAuth, error) {
	if !validUUID(id) {
		return MCPKeyAuth{}, ErrNotFound
	}
	var k MCPKeyAuth
	err := s.pool.QueryRow(ctx, `
		SELECT k.id, k.agent_id, k.tenant_id, k.secret_hash, k.expires_at, k.revoked_at IS NOT NULL,
			a.revoked_at IS NOT NULL, a.groups
		FROM agent_mcp_keys k JOIN agents a ON a.id = k.agent_id AND a.tenant_id = k.tenant_id
		WHERE k.id = $1::uuid`, id).Scan(&k.KeyID, &k.AgentID, &k.Tenant, &k.SecretHash, &k.ExpiresAt,
		&k.KeyRevoked, &k.AgentRevoked, &k.Groups)
	if errors.Is(err, errNoPoolRow) {
		return MCPKeyAuth{}, ErrNotFound
	}
	return k, err
}

// Activity writes agents.last_call_at and agent_mcp_keys.last_used_at for
// authenticated MCP requests, at most once a minute per agent and key, off
// the request path: AgentSeen only takes a lock and may start a goroutine.
type Activity struct {
	pool  *Store
	every time.Duration
	log   *slog.Logger

	mu   sync.Mutex
	last map[string]time.Time
	wg   sync.WaitGroup
}

// NewActivity records at most once per `every` (a minute in the gateway).
func (s *Store) NewActivity(every time.Duration, log *slog.Logger) *Activity {
	return &Activity{pool: s, every: every, log: log, last: map[string]time.Time{}}
}

// AgentSeen implements pipeline.Activity.
func (a *Activity) AgentSeen(agentID, keyID string) {
	now := time.Now()
	key := agentID + "|" + keyID
	a.mu.Lock()
	if t, ok := a.last[key]; ok && now.Sub(t) < a.every {
		a.mu.Unlock()
		return
	}
	if len(a.last) > 50_000 { // bound memory; the SQL condition still throttles
		a.last = map[string]time.Time{}
	}
	a.last[key] = now
	a.wg.Add(1)
	a.mu.Unlock()
	go func() {
		defer a.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := a.pool.touch(ctx, agentID, keyID, a.every); err != nil && a.log != nil {
			a.log.Warn("record agent activity", "error", err, "agent", agentID)
		}
	}()
}

// Wait blocks until every write started so far has finished (tests, shutdown).
func (a *Activity) Wait() { a.wg.Wait() }

func (s *Store) touch(ctx context.Context, agentID, keyID string, every time.Duration) error {
	if !validUUID(agentID) {
		return nil
	}
	secs := max(int64(every/time.Second), 0)
	if _, err := s.pool.Exec(ctx, `
		UPDATE agents SET last_call_at = now()
		WHERE id = $1::uuid AND (last_call_at IS NULL OR last_call_at < now() - make_interval(secs => $2))`,
		agentID, secs); err != nil {
		return err
	}
	if keyID == "" || !validUUID(keyID) {
		return nil
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE agent_mcp_keys SET last_used_at = now()
		WHERE id = $1::uuid AND (last_used_at IS NULL OR last_used_at < now() - make_interval(secs => $2))`,
		keyID, secs)
	return err
}
