package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/auth"
)

// The workspace itself (Phase 8 W1 items 5-7): its settings row, the
// Overview's live counts, the usage meter, closing a workspace and its admin
// API keys. Tenant always comes from the verified caller.

// WorkspaceSettings is what a workspace decided about itself (migration
// 00110). A missing row is every default.
type WorkspaceSettings struct {
	AllowSelfApproval bool       `json:"allow_self_approval"`
	ClosedAt          *time.Time `json:"closed_at"`
	UpdatedBy         *string    `json:"updated_by"`
	UpdatedAt         *time.Time `json:"updated_at"`
}

func (s *Store) WorkspaceSettings(ctx context.Context, tenant string) (WorkspaceSettings, error) {
	var ws WorkspaceSettings
	var updatedBy string
	var updatedAt time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT allow_self_approval, closed_at, updated_by, updated_at
		FROM workspace_settings WHERE tenant_id = $1`, tenant).Scan(&ws.AllowSelfApproval, &ws.ClosedAt, &updatedBy, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return WorkspaceSettings{}, nil
	}
	if err != nil {
		return WorkspaceSettings{}, fmt.Errorf("workspace settings: %w", err)
	}
	ws.UpdatedBy, ws.UpdatedAt = &updatedBy, &updatedAt
	return ws, nil
}

// SetAllowSelfApproval turns the self-approval exception on or off, with its
// admin event. A no-op writes nothing.
func (s *Store) SetAllowSelfApproval(ctx context.Context, tenant string, allow bool, by adminlog.Actor) (WorkspaceSettings, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return WorkspaceSettings{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if err := ensureTenant(ctx, tx, tenant); err != nil {
		return WorkspaceSettings{}, err
	}
	var before bool
	err = tx.QueryRow(ctx, `SELECT allow_self_approval FROM workspace_settings WHERE tenant_id = $1 FOR UPDATE`, tenant).Scan(&before)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return WorkspaceSettings{}, fmt.Errorf("workspace settings: %w", err)
	}
	if errors.Is(err, pgx.ErrNoRows) || before != allow {
		if _, err := tx.Exec(ctx, `
			INSERT INTO workspace_settings (tenant_id, allow_self_approval, updated_by)
			VALUES ($1, $2, $3)
			ON CONFLICT (tenant_id) DO UPDATE
			SET allow_self_approval = EXCLUDED.allow_self_approval, updated_by = EXCLUDED.updated_by, updated_at = now()`,
			tenant, allow, by.ID); err != nil {
			return WorkspaceSettings{}, fmt.Errorf("workspace settings: %w", err)
		}
		if before != allow {
			if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.WorkspaceSelfApproval, adminlog.TargetWorkspace, tenant,
				map[string]any{"allow_self_approval": allow})); err != nil {
				return WorkspaceSettings{}, err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return WorkspaceSettings{}, err
	}
	return s.WorkspaceSettings(ctx, tenant)
}

// WorkspaceClosed reports whether the owner deleted the workspace.
func (s *Store) WorkspaceClosed(ctx context.Context, tenant string) (bool, error) {
	var closed bool
	err := s.pool.QueryRow(ctx, `SELECT closed_at IS NOT NULL FROM workspace_settings WHERE tenant_id = $1`, tenant).Scan(&closed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return closed, err
}

// AgentCreatorSQL is the person behind agent a (an "agents a" row in the
// query): its created_by, or for an agent an admin API key made
// ("apikey:<id>"), the person who made that key. The self-approval checks
// compare it with Principal.Person, so a key can't approve calls of an agent
// its own creator made, and an agent a key made counts as its creator's.
const AgentCreatorSQL = `CASE WHEN a.created_by LIKE 'apikey:%' THEN coalesce(
		(SELECT k.created_by FROM admin_api_keys k
		 WHERE k.tenant_id = a.tenant_id AND k.id::text = substr(a.created_by, 8)), a.created_by)
	ELSE a.created_by END`

// ApprovalAgentCreator is the person behind the agent that made held call id
// (AgentCreatorSQL), for the self-approval guard. ErrNotFound for another
// tenant's call or a bad id.
func (s *Store) ApprovalAgentCreator(ctx context.Context, tenant, callID string) (string, error) {
	if !validUUID(callID) {
		return "", ErrNotFound
	}
	var creator string
	err := s.pool.QueryRow(ctx, `
		SELECT `+AgentCreatorSQL+` FROM tool_calls c JOIN agents a ON a.id = c.agent_id
		WHERE c.id = $1 AND c.tenant_id = $2`, callID, tenant).Scan(&creator)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return creator, err
}

// Overview is the Overview page in one round trip: what the "Get set up"
// checklist needs and the tiles beside it (audit CUX-21).
type Overview struct {
	Documents struct {
		Total      int `json:"total"`
		Ready      int `json:"ready"`
		Processing int `json:"processing"`
		Failed     int `json:"failed"`
	} `json:"documents"`
	Agents struct {
		Active    int `json:"active"`
		Revoked   int `json:"revoked"`
		Called24h int `json:"called_24h"`
	} `json:"agents"`
	// Grants on agents that are not revoked.
	Grants int `json:"grants"`
	// Calls24h counts the last 24 hours of audit rows by decision.
	Calls24h        map[string]int `json:"calls_24h"`
	FirstCallAt     *time.Time     `json:"first_call_at"`
	FirstDecisionAt *time.Time     `json:"first_decision_at"`
	PendingCalls    int            `json:"pending_approvals"`
	Recent          []RecentCall   `json:"recent"`
}

// RecentCall is one of the latest audit rows.
type RecentCall struct {
	ID        int64     `json:"id"`
	AgentID   string    `json:"agent_id"`
	AgentName *string   `json:"agent_name"`
	Tool      string    `json:"tool"`
	Decision  string    `json:"decision"`
	CreatedAt time.Time `json:"created_at"`
	CallID    *string   `json:"call_id"`
}

// WorkspaceOverview counts the caller's view: documents follow the same ACL
// rule as the document list (groups from the token).
func (s *Store) WorkspaceOverview(ctx context.Context, tenant string, groups []string) (Overview, error) {
	if groups == nil {
		groups = []string{}
	}
	var o Overview
	err := s.pool.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM documents d WHERE d.tenant_id = $1 AND (cardinality(d.acl) = 0 OR d.acl && $2::text[])),
			(SELECT count(*) FROM documents d WHERE d.tenant_id = $1 AND d.status = 'ready' AND (cardinality(d.acl) = 0 OR d.acl && $2::text[])),
			(SELECT count(*) FROM documents d WHERE d.tenant_id = $1 AND d.status IN ('pending', 'ingesting') AND (cardinality(d.acl) = 0 OR d.acl && $2::text[])),
			(SELECT count(*) FROM documents d WHERE d.tenant_id = $1 AND d.status = 'failed' AND (cardinality(d.acl) = 0 OR d.acl && $2::text[])),
			(SELECT count(*) FROM agents WHERE tenant_id = $1 AND revoked_at IS NULL),
			(SELECT count(*) FROM agents WHERE tenant_id = $1 AND revoked_at IS NOT NULL),
			(SELECT count(DISTINCT agent_id) FROM audit_events WHERE tenant_id = $1 AND created_at > now() - interval '24 hours'),
			(SELECT count(*) FROM grants g JOIN agents a ON a.id = g.agent_id WHERE g.tenant_id = $1 AND a.revoked_at IS NULL),
			(SELECT min(created_at) FROM audit_events WHERE tenant_id = $1),
			(SELECT min(decided_at) FROM tool_calls WHERE tenant_id = $1 AND status IN ('approved', 'rejected')),
			(SELECT count(*) FROM tool_calls WHERE tenant_id = $1 AND status = 'pending' AND expires_at > now())`,
		tenant, groups).Scan(
		&o.Documents.Total, &o.Documents.Ready, &o.Documents.Processing, &o.Documents.Failed,
		&o.Agents.Active, &o.Agents.Revoked, &o.Agents.Called24h, &o.Grants,
		&o.FirstCallAt, &o.FirstDecisionAt, &o.PendingCalls)
	if err != nil {
		return Overview{}, fmt.Errorf("overview: %w", err)
	}

	o.Calls24h = map[string]int{}
	rows, err := s.pool.Query(ctx, `
		SELECT decision, count(*) FROM audit_events
		WHERE tenant_id = $1 AND created_at > now() - interval '24 hours'
		GROUP BY decision`, tenant)
	if err != nil {
		return Overview{}, fmt.Errorf("overview calls: %w", err)
	}
	for rows.Next() {
		var decision string
		var n int
		if err := rows.Scan(&decision, &n); err != nil {
			rows.Close()
			return Overview{}, err
		}
		o.Calls24h[decision] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Overview{}, err
	}

	rows, err = s.pool.Query(ctx, `
		SELECT e.id, e.agent_id, a.name, e.tool_name, e.decision, e.created_at, e.call_id
		FROM audit_events e LEFT JOIN agents a ON a.id = e.agent_id
		WHERE e.tenant_id = $1
		ORDER BY e.id DESC LIMIT 5`, tenant)
	if err != nil {
		return Overview{}, fmt.Errorf("overview recent: %w", err)
	}
	o.Recent, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (RecentCall, error) {
		var c RecentCall
		err := row.Scan(&c.ID, &c.AgentID, &c.AgentName, &c.Tool, &c.Decision, &c.CreatedAt, &c.CallID)
		return c, err
	})
	if err != nil {
		return Overview{}, fmt.Errorf("overview recent: %w", err)
	}
	if o.Recent == nil {
		o.Recent = []RecentCall{}
	}
	return o, nil
}

// WorkspaceCounts is the workspace's use against its caps (audit CPR-17).
type WorkspaceCounts struct {
	Documents       int   `json:"documents"`
	Bytes           int64 `json:"bytes"`
	Agents          int   `json:"agents"`
	UploadsLastHour int   `json:"uploads_last_hour"`
}

// WorkspaceUsage counts every document of the tenant (caps apply to all of
// them, whatever the caller's groups) and its active agents. UploadsLastHour
// counts files people uploaded in the last hour; documents from a sample load
// (sample://) are not uploads and the hourly upload limit never counts them.
func (s *Store) WorkspaceUsage(ctx context.Context, tenant string) (WorkspaceCounts, error) {
	var u WorkspaceCounts
	err := s.pool.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM documents WHERE tenant_id = $1),
			(SELECT COALESCE(sum(size_bytes), 0) FROM documents WHERE tenant_id = $1),
			(SELECT count(*) FROM agents WHERE tenant_id = $1 AND revoked_at IS NULL),
			(SELECT count(*) FROM documents WHERE tenant_id = $1 AND created_at > now() - interval '1 hour'
				AND source_uri NOT LIKE 'sample://%')`,
		tenant).Scan(&u.Documents, &u.Bytes, &u.Agents, &u.UploadsLastHour)
	if err != nil {
		return WorkspaceCounts{}, fmt.Errorf("usage: %w", err)
	}
	return u, nil
}

// Closed is what deleting a workspace did.
type Closed struct {
	ClosedAt      time.Time `json:"closed_at"`
	AgentsRevoked int       `json:"agents_revoked"`
	KeysRevoked   int       `json:"api_keys_revoked"`
	Documents     int       `json:"documents_deleted"`
}

// ErrClosed is a workspace that is already closed.
var ErrClosed = errors.New("workspace closed")

// CloseWorkspace is the owner's Delete workspace, in one transaction: every
// agent and API key is revoked, every document is deleted (chunks and jobs by
// cascade, a deletion trace each, stored files through the storage outbox
// like a single delete), and the workspace is marked closed, after which the
// gateway answers 403 on every route for it. The admin log and the audit log
// stay: they are append-only, and the record of what happened outlives it.
func (s *Store) CloseWorkspace(ctx context.Context, tenant string, by adminlog.Actor) (Closed, error) {
	if tenant == "" {
		return Closed{}, ErrNoTenant
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Closed{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	// Deleting every document can take longer than the pool's 5 s per
	// statement, and the job locks below wait on the ingest worker's writes.
	if err := allowSlow(ctx, tx, 2*time.Minute, time.Minute); err != nil {
		return Closed{}, err
	}
	if err := ensureTenant(ctx, tx, tenant); err != nil {
		return Closed{}, err
	}
	var already bool
	err = tx.QueryRow(ctx, `SELECT closed_at IS NOT NULL FROM workspace_settings WHERE tenant_id = $1 FOR UPDATE`, tenant).Scan(&already)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Closed{}, fmt.Errorf("close workspace: %w", err)
	}
	if already {
		return Closed{}, ErrClosed
	}

	var c Closed
	tag, err := tx.Exec(ctx, `UPDATE agents SET revoked_at = now() WHERE tenant_id = $1 AND revoked_at IS NULL`, tenant)
	if err != nil {
		return Closed{}, fmt.Errorf("close workspace agents: %w", err)
	}
	c.AgentsRevoked = int(tag.RowsAffected())
	tag, err = tx.Exec(ctx, `UPDATE admin_api_keys SET revoked_at = now() WHERE tenant_id = $1 AND revoked_at IS NULL`, tenant)
	if err != nil {
		return Closed{}, fmt.Errorf("close workspace keys: %w", err)
	}
	c.KeysRevoked = int(tag.RowsAffected())

	// Its MCP servers go with their credentials, tools and grants.
	if _, err := tx.Exec(ctx, `
		DELETE FROM grants g USING tools t WHERE t.tenant_id = $1 AND g.tenant_id = $1 AND g.tool_name = t.name`, tenant); err != nil {
		return Closed{}, fmt.Errorf("close workspace grants: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM mcp_upstreams WHERE tenant_id = $1`, tenant); err != nil {
		return Closed{}, fmt.Errorf("close workspace servers: %w", err)
	}

	// Running jobs hold their document's row; lock them like a single delete.
	if _, err := tx.Exec(ctx, `
		SELECT j.id FROM ingest_jobs j JOIN documents d ON d.id = j.document_id
		WHERE d.tenant_id = $1 FOR UPDATE OF j`, tenant); err != nil {
		return Closed{}, fmt.Errorf("close workspace lock jobs: %w", err)
	}
	err = tx.QueryRow(ctx, `
		WITH counted AS (
			SELECT d.id, d.title, d.source_uri, d.mime, d.size_bytes,
			       (SELECT count(*) FROM chunks c WHERE c.document_id = d.id)::int AS chunks
			FROM documents d WHERE d.tenant_id = $1
		), gone AS (
			DELETE FROM documents d USING counted c WHERE d.id = c.id
			RETURNING d.id
		), traced AS (
			INSERT INTO document_deletions (tenant_id, document_id, title, mime, size_bytes, chunks, actor)
			SELECT $1, c.id, c.title, c.mime, c.size_bytes, c.chunks, $2 FROM counted c JOIN gone g ON g.id = c.id
			RETURNING 1
		), outbox AS (
			INSERT INTO storage_deletions (tenant_id, source_uri, not_before)
			SELECT $1, c.source_uri, now() + make_interval(secs => $3) FROM counted c JOIN gone g ON g.id = c.id
			RETURNING 1
		)
		-- Data-modifying CTEs run to completion whether or not this reads them.
		SELECT count(*)::int FROM gone`,
		tenant, by.ID, storageLease.Seconds()).Scan(&c.Documents)
	if err != nil {
		return Closed{}, fmt.Errorf("close workspace documents: %w", err)
	}

	if err := tx.QueryRow(ctx, `
		INSERT INTO workspace_settings (tenant_id, closed_at, closed_by, updated_by)
		VALUES ($1, now(), $2, $2)
		ON CONFLICT (tenant_id) DO UPDATE
		SET closed_at = now(), closed_by = EXCLUDED.closed_by, updated_by = EXCLUDED.updated_by, updated_at = now()
		RETURNING closed_at`, tenant, by.ID).Scan(&c.ClosedAt); err != nil {
		return Closed{}, fmt.Errorf("close workspace: %w", err)
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.WorkspaceDelete, adminlog.TargetWorkspace, tenant,
		map[string]any{"agents_revoked": c.AgentsRevoked, "api_keys_revoked": c.KeysRevoked, "documents_deleted": c.Documents})); err != nil {
		return Closed{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Closed{}, err
	}
	return c, nil
}

// ensureTenant creates the tenants row the settings and keys reference. A
// workspace exists as a token claim first; its row appears on first write.
func ensureTenant(ctx context.Context, tx pgx.Tx, tenant string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, $1) ON CONFLICT (id) DO NOTHING`, tenant); err != nil {
		return fmt.Errorf("tenant row: %w", err)
	}
	return nil
}

// --- Admin API keys ---------------------------------------------------------

// APIKey is a key as listed: never its secret or hash.
type APIKey struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Scope      string     `json:"scope"`
	Last4      string     `json:"last4"`
	CreatedBy  string     `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
}

const apiKeyColumns = `id, name, scope, last4, created_by, created_at, expires_at, last_used_at, revoked_at`

func scanAPIKey(row pgx.Row) (APIKey, error) {
	var k APIKey
	err := row.Scan(&k.ID, &k.Name, &k.Scope, &k.Last4, &k.CreatedBy, &k.CreatedAt, &k.ExpiresAt, &k.LastUsedAt, &k.RevokedAt)
	return k, err
}

// MaxAPIKeys caps a workspace's unrevoked keys.
const MaxAPIKeys = 50

// CreateAPIKey stores a new key's hash under id (auth.NewAPIKeyID; the token
// embeds it, so it is made before the row). ErrConflict past MaxAPIKeys.
func (s *Store) CreateAPIKey(ctx context.Context, tenant, id, name, scope, secretHash, last4 string, expiresAt *time.Time, by adminlog.Actor) (APIKey, error) {
	if tenant == "" {
		return APIKey{}, ErrNoTenant
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return APIKey{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if err := ensureTenant(ctx, tx, tenant); err != nil {
		return APIKey{}, err
	}
	var live int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM admin_api_keys WHERE tenant_id = $1 AND revoked_at IS NULL`, tenant).Scan(&live); err != nil {
		return APIKey{}, err
	}
	if live >= MaxAPIKeys {
		return APIKey{}, ErrConflict
	}
	k, err := scanAPIKey(tx.QueryRow(ctx, `
		INSERT INTO admin_api_keys (id, tenant_id, name, scope, secret_hash, last4, created_by, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING `+apiKeyColumns, id, tenant, name, scope, secretHash, last4, by.ID, expiresAt))
	if err != nil {
		return APIKey{}, fmt.Errorf("create api key: %w", err)
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.APIKeyCreate, adminlog.TargetAPIKey, k.ID,
		map[string]any{"name": name, "scope": scope, "last4": last4, "expires_at": expiresAt})); err != nil {
		return APIKey{}, err
	}
	return k, tx.Commit(ctx)
}

// APIKeys lists a workspace's keys, unrevoked first, newest first.
func (s *Store) APIKeys(ctx context.Context, tenant string) ([]APIKey, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+apiKeyColumns+` FROM admin_api_keys WHERE tenant_id = $1
		ORDER BY revoked_at IS NOT NULL, created_at DESC LIMIT 200`, tenant)
	if err != nil {
		return nil, fmt.Errorf("api keys: %w", err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (APIKey, error) { return scanAPIKey(row) })
	if err != nil {
		return nil, fmt.Errorf("api keys: %w", err)
	}
	if keys == nil {
		keys = []APIKey{}
	}
	return keys, nil
}

// RevokeAPIKey revokes one key, idempotently: revoking a revoked key returns
// it unchanged and logs nothing.
func (s *Store) RevokeAPIKey(ctx context.Context, tenant, id string, by adminlog.Actor) (APIKey, error) {
	if !validUUID(id) {
		return APIKey{}, ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return APIKey{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	k, err := scanAPIKey(tx.QueryRow(ctx, `
		UPDATE admin_api_keys SET revoked_at = now()
		WHERE id = $1 AND tenant_id = $2 AND revoked_at IS NULL
		RETURNING `+apiKeyColumns, id, tenant))
	if errors.Is(err, pgx.ErrNoRows) {
		k, err = scanAPIKey(tx.QueryRow(ctx, `SELECT `+apiKeyColumns+` FROM admin_api_keys WHERE id = $1 AND tenant_id = $2`, id, tenant))
		if errors.Is(err, pgx.ErrNoRows) {
			return APIKey{}, ErrNotFound
		}
		return k, err
	}
	if err != nil {
		return APIKey{}, fmt.Errorf("revoke api key: %w", err)
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.APIKeyRevoke, adminlog.TargetAPIKey, k.ID,
		map[string]any{"name": k.Name, "last4": k.Last4})); err != nil {
		return APIKey{}, err
	}
	return k, tx.Commit(ctx)
}

// APIKey reads a key for the verifier (auth.APIKeyStore).
func (s *Store) APIKey(ctx context.Context, id string) (auth.APIKeyRecord, error) {
	if !validUUID(id) {
		return auth.APIKeyRecord{}, auth.ErrAPIKeyNotFound
	}
	var r auth.APIKeyRecord
	var scope string
	// api_key_creator_role (00210): the creator's role in the workspace now,
	// so a demoted or removed admin's keys lose what they lost.
	err := s.pool.QueryRow(ctx, `
		SELECT id, tenant_id, name, scope, secret_hash, created_by, coalesce(api_key_creator_role(tenant_id, created_by), ''),
		       expires_at, revoked_at, origin = 'cli'
		FROM admin_api_keys WHERE id = $1`, id).Scan(&r.ID, &r.Tenant, &r.Name, &scope, &r.SecretHash, &r.CreatedBy, &r.CreatorRole,
		&r.ExpiresAt, &r.RevokedAt, &r.CLI)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.APIKeyRecord{}, auth.ErrAPIKeyNotFound
	}
	if err != nil {
		return auth.APIKeyRecord{}, fmt.Errorf("api key: %w", err)
	}
	r.Scope = auth.APIKeyScope(scope)
	return r, nil
}

// TouchAPIKey stamps last_used_at at most once a minute per key, so a busy
// script costs one write a minute, not one per request.
func (s *Store) TouchAPIKey(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE admin_api_keys SET last_used_at = now()
		WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < now() - interval '1 minute')`, id)
	return err
}
