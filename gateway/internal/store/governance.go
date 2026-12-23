package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Agents, tools and grants. Every query takes the tenant from a verified token
// and has it in its WHERE clause; no function here lets a caller name another
// tenant's agent and get an answer that differs from "not found".

var (
	ErrNotFound  = errors.New("not found")
	ErrConflict  = errors.New("conflict")
	ErrNoTenant  = errors.New("no tenant")
	errNoPoolRow = pgx.ErrNoRows
)

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// validUUID guards the uuid comparisons below. They compare natively (so the
// primary key and agent indexes are used), which would make anything that is
// not a uuid a cast error; such an id names no agent, so it is "not found".
func validUUID(s string) bool { return uuidPattern.MatchString(s) }

type Agent struct {
	ID        string     `json:"id"`
	TenantID  string     `json:"tenant_id"`
	Name      string     `json:"name"`
	ClientID  string     `json:"client_id"`
	CreatedBy string     `json:"created_by"`
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at"`
	Grants    []string   `json:"grants"`
}

const agentColumns = `a.id, a.tenant_id, a.name, a.client_id, a.created_by, a.created_at, a.revoked_at,
	COALESCE((SELECT array_agg(g.tool_name ORDER BY g.tool_name) FROM grants g WHERE g.agent_id = a.id), '{}')`

func scanAgent(row pgx.Row) (Agent, error) {
	var a Agent
	err := row.Scan(&a.ID, &a.TenantID, &a.Name, &a.ClientID, &a.CreatedBy, &a.CreatedAt, &a.RevokedAt, &a.Grants)
	return a, err
}

func (s *Store) CreateAgent(ctx context.Context, tenant, name, clientID, secretHash, createdBy string) (Agent, error) {
	if tenant == "" {
		return Agent{}, ErrNoTenant
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Agent{}, fmt.Errorf("create agent: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	a, err := scanAgent(tx.QueryRow(ctx, `
		WITH a AS (
			INSERT INTO agents (tenant_id, name, client_id, secret_hash, created_by)
			VALUES ($1, $2, $3, $4, $5)
			RETURNING *)
		SELECT a.id, a.tenant_id, a.name, a.client_id, a.created_by, a.created_at, a.revoked_at, '{}'::text[] FROM a`,
		tenant, name, clientID, secretHash, createdBy))
	if err != nil {
		return Agent{}, err
	}
	// A new workspace gets the sample company's mock directory and accounts,
	// so lookup_user and reset_password work in the samples (a no-op for a
	// workspace that already has its own).
	if _, err := tx.Exec(ctx, `SELECT seed_sample_directory($1)`, tenant); err != nil {
		return Agent{}, fmt.Errorf("seed sample directory: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Agent{}, fmt.Errorf("create agent: %w", err)
	}
	return a, nil
}

func (s *Store) Agents(ctx context.Context, tenant string) ([]Agent, error) {
	if tenant == "" {
		return nil, ErrNoTenant
	}
	rows, err := s.pool.Query(ctx, `SELECT `+agentColumns+` FROM agents a WHERE a.tenant_id = $1 ORDER BY a.created_at DESC`, tenant)
	if err != nil {
		return nil, fmt.Errorf("agents: %w", err)
	}
	defer rows.Close()
	out := []Agent{}
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// RevokeAgent is idempotent: revoking twice keeps the first timestamp.
func (s *Store) RevokeAgent(ctx context.Context, tenant, id string) (Agent, error) {
	if tenant == "" {
		return Agent{}, ErrNoTenant
	}
	if !validUUID(id) {
		return Agent{}, ErrNotFound
	}
	row := s.pool.QueryRow(ctx, `
		WITH a AS (
			UPDATE agents SET revoked_at = COALESCE(revoked_at, now())
			WHERE id = $2::uuid AND tenant_id = $1
			RETURNING *)
		SELECT `+agentColumns+` FROM a`, tenant, id)
	a, err := scanAgent(row)
	if errors.Is(err, errNoPoolRow) {
		return Agent{}, ErrNotFound
	}
	return a, err
}

// AgentCredential is what /oauth/token needs to check a client.
type AgentCredential struct {
	ID         string
	TenantID   string
	SecretHash string
	Revoked    bool
}

func (s *Store) AgentByClientID(ctx context.Context, clientID string) (AgentCredential, error) {
	var c AgentCredential
	err := s.pool.QueryRow(ctx,
		`SELECT id, tenant_id, secret_hash, revoked_at IS NOT NULL FROM agents WHERE client_id = $1`, clientID,
	).Scan(&c.ID, &c.TenantID, &c.SecretHash, &c.Revoked)
	if errors.Is(err, errNoPoolRow) {
		return AgentCredential{}, ErrNotFound
	}
	return c, err
}

// AgentActive is stage 1's revocation check: the agent exists, belongs to the
// tenant its token names, and has not been revoked.
func (s *Store) AgentActive(ctx context.Context, id, tenant string) (bool, error) {
	if !validUUID(id) {
		return false, nil
	}
	var ok bool
	err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM agents WHERE id = $1::uuid AND tenant_id = $2 AND revoked_at IS NULL)`,
		id, tenant).Scan(&ok)
	return ok, err
}

type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
	Risk        string          `json:"risk"`
	Enabled     bool            `json:"enabled"`
}

// Tools is the registry. It is global (the same tools exist for every
// tenant); what differs per tenant is who is granted them.
func (s *Store) Tools(ctx context.Context) ([]Tool, error) {
	rows, err := s.pool.Query(ctx, `SELECT name, description, input_schema, risk, enabled FROM tools ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("tools: %w", err)
	}
	defer rows.Close()
	out := []Tool{}
	for rows.Next() {
		var t Tool
		if err := rows.Scan(&t.Name, &t.Description, &t.InputSchema, &t.Risk, &t.Enabled); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

type Grant struct {
	AgentID   string    `json:"agent_id"`
	ToolName  string    `json:"tool"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

func (s *Store) Grants(ctx context.Context, tenant, agentID string) ([]Grant, error) {
	if tenant == "" {
		return nil, ErrNoTenant
	}
	if agentID != "" && !validUUID(agentID) {
		return []Grant{}, nil
	}
	// The agent filter is spelt out rather than ($2 = '' OR ...): a cast of
	// '' to uuid would fail even when the OR could skip it.
	where, args := `tenant_id = $1`, []any{tenant}
	if agentID != "" {
		where, args = where+` AND agent_id = $2::uuid`, append(args, agentID)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT agent_id, tool_name, created_by, created_at FROM grants
		WHERE `+where+`
		ORDER BY agent_id, tool_name`, args...)
	if err != nil {
		return nil, fmt.Errorf("grants: %w", err)
	}
	defer rows.Close()
	out := []Grant{}
	for rows.Next() {
		var g Grant
		if err := rows.Scan(&g.AgentID, &g.ToolName, &g.CreatedBy, &g.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// CreateGrant only inserts when the agent is in the caller's tenant and the
// tool exists; otherwise ErrNotFound. Granting twice is a no-op.
func (s *Store) CreateGrant(ctx context.Context, tenant, agentID, tool, createdBy string) (Grant, error) {
	if tenant == "" {
		return Grant{}, ErrNoTenant
	}
	if !validUUID(agentID) {
		return Grant{}, ErrNotFound
	}
	var g Grant
	err := s.pool.QueryRow(ctx, `
		INSERT INTO grants (tenant_id, agent_id, tool_name, created_by)
		SELECT a.tenant_id, a.id, t.name, $4
		FROM agents a, tools t
		WHERE a.id = $2::uuid AND a.tenant_id = $1 AND t.name = $3
		ON CONFLICT (agent_id, tool_name) DO UPDATE SET tool_name = EXCLUDED.tool_name
		RETURNING agent_id, tool_name, created_by, created_at`,
		tenant, agentID, tool, createdBy).Scan(&g.AgentID, &g.ToolName, &g.CreatedBy, &g.CreatedAt)
	if errors.Is(err, errNoPoolRow) {
		return Grant{}, ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "22P02" { // not a uuid
		return Grant{}, ErrNotFound
	}
	return g, err
}

func (s *Store) DeleteGrant(ctx context.Context, tenant, agentID, tool string) error {
	if tenant == "" {
		return ErrNoTenant
	}
	if !validUUID(agentID) {
		return ErrNotFound
	}
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM grants WHERE tenant_id = $1 AND agent_id = $2::uuid AND tool_name = $3`, tenant, agentID, tool)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// GrantedTools is the set of enabled tools one agent may call. tools/list is
// built from it, and stage 3 asks HasGrant for the one tool being called.
func (s *Store) GrantedTools(ctx context.Context, tenant, agentID string) ([]string, error) {
	if !validUUID(agentID) {
		return []string{}, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT g.tool_name FROM grants g JOIN tools t ON t.name = g.tool_name
		WHERE g.tenant_id = $1 AND g.agent_id = $2::uuid AND t.enabled
		ORDER BY g.tool_name`, tenant, agentID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// A revoked agent has no grants: revocation keeps its grant rows (so the
// Grants page and the audit keep their meaning) but they stop counting. Stage
// 1 already refuses a revoked agent's calls; this is what stops a person from
// approving a call the agent made before it was revoked.
func (s *Store) HasGrant(ctx context.Context, tenant, agentID, tool string) (bool, error) {
	if !validUUID(agentID) {
		return false, nil
	}
	var ok bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM grants g
			JOIN tools t ON t.name = g.tool_name
			JOIN agents a ON a.id = g.agent_id
		WHERE g.tenant_id = $1 AND g.agent_id = $2::uuid AND g.tool_name = $3
			AND t.enabled AND a.revoked_at IS NULL)`,
		tenant, agentID, tool).Scan(&ok)
	return ok, err
}
