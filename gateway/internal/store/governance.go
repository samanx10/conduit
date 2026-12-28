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

	"github.com/samanx10/conduit/gateway/internal/adminlog"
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
	ID          string     `json:"id"`
	TenantID    string     `json:"tenant_id"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	ClientID    string     `json:"client_id"`
	CreatedBy   string     `json:"created_by"`
	CreatedAt   time.Time  `json:"created_at"`
	RevokedAt   *time.Time `json:"revoked_at"`
	Grants      []string   `json:"grants"`
	// Groups are the document ACL groups the agent reads as.
	Groups []string `json:"groups"`
	// Last successful /oauth/token and last authenticated MCP request, each
	// written at most once a minute. Both nil: never connected.
	LastTokenAt *time.Time `json:"last_token_at"`
	LastCallAt  *time.Time `json:"last_call_at"`
	// When the secret was last rotated, and until when the replaced one still
	// works (nil once the overlap is over).
	SecretRotatedAt   *time.Time `json:"secret_rotated_at"`
	OldSecretValidTo  *time.Time `json:"old_secret_valid_until"`
	Calls24h          *CallCount `json:"calls_24h,omitempty"`
	ActiveMCPKeyCount int        `json:"active_mcp_keys"`
	// ConfigKey and Marker are set when a file manages the agent (ADR-011);
	// Managed is what the API shows of them, drift included, null otherwise.
	ConfigKey string   `json:"-"`
	Marker    *Marker  `json:"-"`
	Managed   *Managed `json:"managed"`
}

// CallCount is an agent's tool calls in the last 24 hours, by outcome.
// Denied counts every refusal (DENIED, INVALID_ARGS, RATE_LIMITED), the
// summarised ones included.
type CallCount struct {
	Allowed int64 `json:"allowed"`
	Denied  int64 `json:"denied"`
	Held    int64 `json:"held"`
}

const agentColumns = `a.id, a.tenant_id, a.name, a.description, a.client_id, a.created_by, a.created_at, a.revoked_at,
	COALESCE((SELECT array_agg(g.tool_name ORDER BY g.tool_name) FROM grants g WHERE g.agent_id = a.id), '{}'),
	a.groups, a.last_token_at, a.last_call_at, a.secret_rotated_at,
	CASE WHEN a.prev_secret_expires_at > now() THEN a.prev_secret_expires_at END,
	(SELECT count(*) FROM agent_mcp_keys k WHERE k.agent_id = a.id AND k.revoked_at IS NULL AND k.expires_at > now())::int,
	a.config_key, a.managed_by`

func scanAgent(row pgx.Row) (Agent, error) {
	var a Agent
	var key *string
	var marker []byte
	err := row.Scan(&a.ID, &a.TenantID, &a.Name, &a.Description, &a.ClientID, &a.CreatedBy, &a.CreatedAt, &a.RevokedAt,
		&a.Grants, &a.Groups, &a.LastTokenAt, &a.LastCallAt, &a.SecretRotatedAt, &a.OldSecretValidTo, &a.ActiveMCPKeyCount,
		&key, &marker)
	if a.Groups == nil {
		a.Groups = []string{}
	}
	if err != nil {
		return a, err
	}
	return a, a.setMarker(key, marker)
}

// CreateAgent inserts an agent with no grants and its agent.create admin
// event together. CreateAgentWith also takes grants, groups and a description.
func (s *Store) CreateAgent(ctx context.Context, tenant, name, clientID, secretHash string, by adminlog.Actor) (Agent, error) {
	return s.CreateAgentWith(ctx, tenant, NewAgent{Name: name, ClientID: clientID, SecretHash: secretHash}, by)
}

// Agents lists a tenant's agents, newest first, with their 24-hour call counts.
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	counts, err := s.callCounts24h(ctx, tenant)
	if err != nil {
		return nil, err
	}
	for i := range out {
		c := counts[out[i].ID]
		out[i].Calls24h = &c
	}
	return out, nil
}

// callCounts24h counts each agent's audit rows of the last day by outcome,
// adding the refusals that were summarised into a row (00080).
func (s *Store) callCounts24h(ctx context.Context, tenant string) (map[string]CallCount, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT e.agent_id::text, e.decision, count(*) + COALESCE(sum(c.suppressed_count), 0)
		FROM audit_events e
		LEFT JOIN audit_refusal_counts c ON c.first_audit_id = e.id
		WHERE e.tenant_id = $1 AND e.created_at > now() - interval '24 hours'
			AND e.decision IN ('ALLOWED', 'DENIED', 'INVALID_ARGS', 'RATE_LIMITED', 'PENDING_APPROVAL')
		GROUP BY 1, 2`, tenant)
	if err != nil {
		return nil, fmt.Errorf("agent call counts: %w", err)
	}
	defer rows.Close()
	out := map[string]CallCount{}
	for rows.Next() {
		var id, decision string
		var n int64
		if err := rows.Scan(&id, &decision, &n); err != nil {
			return nil, err
		}
		c := out[id]
		switch decision {
		case "ALLOWED":
			c.Allowed += n
		case "PENDING_APPROVAL":
			c.Held += n
		default:
			c.Denied += n
		}
		out[id] = c
	}
	return out, rows.Err()
}

// RevokeAgent is idempotent: revoking twice keeps the first timestamp, and
// only the first revoke writes an agent.revoke admin event.
func (s *Store) RevokeAgent(ctx context.Context, tenant, id string, by adminlog.Actor) (Agent, error) {
	if tenant == "" {
		return Agent{}, ErrNoTenant
	}
	if !validUUID(id) {
		return Agent{}, ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Agent{}, fmt.Errorf("revoke agent: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	a, err := s.RevokeAgentTx(ctx, tx, tenant, id, by)
	if err != nil {
		return Agent{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Agent{}, fmt.Errorf("revoke agent: %w", err)
	}
	return a, nil
}

// RevokeAgentTx is RevokeAgent inside the caller's transaction (a config
// apply with prune revokes through it).
func (s *Store) RevokeAgentTx(ctx context.Context, tx pgx.Tx, tenant, id string, by adminlog.Actor) (Agent, error) {
	if !validUUID(id) {
		return Agent{}, ErrNotFound
	}
	var active bool
	err := tx.QueryRow(ctx, `SELECT revoked_at IS NULL FROM agents WHERE id = $2::uuid AND tenant_id = $1 FOR UPDATE`,
		tenant, id).Scan(&active)
	if errors.Is(err, errNoPoolRow) {
		return Agent{}, ErrNotFound
	}
	if err != nil {
		return Agent{}, fmt.Errorf("revoke agent: %w", err)
	}
	a, err := scanAgent(tx.QueryRow(ctx, `
		WITH a AS (
			UPDATE agents SET revoked_at = COALESCE(revoked_at, now())
			WHERE id = $2::uuid AND tenant_id = $1
			RETURNING *)
		SELECT `+agentColumns+` FROM a`, tenant, id))
	if err != nil {
		return Agent{}, fmt.Errorf("revoke agent: %w", err)
	}
	if active {
		if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.AgentRevoke, adminlog.TargetAgent, a.ID,
			map[string]any{"name": a.Name})); err != nil {
			return Agent{}, err
		}
	}
	return a, nil
}

// AgentCredential is what /oauth/token needs to check a client.
type AgentCredential struct {
	ID         string
	TenantID   string
	SecretHash string
	// PrevSecretHash is the secret a rotation replaced, while its overlap
	// window lasts; empty otherwise.
	PrevSecretHash string
	Revoked        bool
	LastTokenAt    *time.Time
}

func (s *Store) AgentByClientID(ctx context.Context, clientID string) (AgentCredential, error) {
	var c AgentCredential
	err := s.pool.QueryRow(ctx, `
		SELECT id, tenant_id, secret_hash,
			CASE WHEN prev_secret_expires_at > now() THEN prev_secret_hash ELSE '' END,
			revoked_at IS NOT NULL, last_token_at
		FROM agents WHERE client_id = $1`, clientID,
	).Scan(&c.ID, &c.TenantID, &c.SecretHash, &c.PrevSecretHash, &c.Revoked, &c.LastTokenAt)
	if errors.Is(err, errNoPoolRow) {
		return AgentCredential{}, ErrNotFound
	}
	return c, err
}

// AgentAuth is what stage 1 reads about the agent a token names.
type AgentAuth struct {
	Active bool
	Groups []string
}

// AgentState is stage 1's revocation check: the agent exists, belongs to the
// tenant its token names, and has not been revoked. It also returns the
// agent's document groups for stage 2.
func (s *Store) AgentState(ctx context.Context, id, tenant string) (AgentAuth, error) {
	if !validUUID(id) {
		return AgentAuth{}, nil
	}
	var out AgentAuth
	err := s.pool.QueryRow(ctx,
		`SELECT true, groups FROM agents WHERE id = $1::uuid AND tenant_id = $2 AND revoked_at IS NULL`,
		id, tenant).Scan(&out.Active, &out.Groups)
	if errors.Is(err, errNoPoolRow) {
		return AgentAuth{}, nil
	}
	return out, err
}

// AgentActive reports whether the agent is active in tenant.
func (s *Store) AgentActive(ctx context.Context, id, tenant string) (bool, error) {
	st, err := s.AgentState(ctx, id, tenant)
	return st.Active, err
}

// Tool kinds and review states (migration 00220).
const (
	ToolBuiltin = "builtin"
	ToolMCP     = "mcp"

	ReviewOK      = "ok"
	ReviewNew     = "new"
	ReviewChanged = "changed"
	ReviewRemoved = "removed"
)

// ToolJoin matches grant g to its tool t: a built-in, or one the grant's own
// workspace has. Grants name tools without a foreign key, so every query that
// reads a grant's tool must join through this and nothing looser.
const ToolJoin = ` JOIN tools t ON t.name = g.tool_name AND (t.tenant_id IS NULL OR t.tenant_id = g.tenant_id) `

// ToolUsable is the condition on t for a tool that may be offered and run.
const ToolUsable = ` t.enabled AND t.review_state <> 'removed' `

// ToolLiveHashSQL is the hash of t's newest known definition: the one waiting
// for a review if there is one, else the reviewed one. NULL for built-ins.
const ToolLiveHashSQL = `COALESCE(t.pending_spec ->> 'spec_hash', t.spec_hash)`

// ToolRiskSQL is t's effective risk (Tool.EffectiveRisk).
const ToolRiskSQL = `CASE WHEN t.review_state = 'ok' THEN t.risk ELSE 'high' END`

type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
	// Risk is what a person set. What the pipeline goes by is EffectiveRisk.
	Risk        string  `json:"risk"`
	Enabled     bool    `json:"enabled"`
	Kind        string  `json:"kind"`
	Title       *string `json:"title"`
	ReviewState string  `json:"review_state"`
	// UpstreamID is the MCP server it came from; empty for built-ins.
	UpstreamID string `json:"-"`
	// UpstreamName is the tool's name on its MCP server; empty for built-ins.
	UpstreamName string `json:"-"`
	// LiveHash identifies the newest known definition (ToolLiveHashSQL); empty
	// for built-ins, whose definition only changes with the gateway.
	LiveHash string `json:"-"`
}

// EffectiveRisk is high for a tool whose current definition nobody has
// reviewed, whatever risk it was given before.
func (t Tool) EffectiveRisk() string {
	if t.ReviewState != "" && t.ReviewState != ReviewOK {
		return "high"
	}
	return t.Risk
}

// A tool of a switched-off server is off too.
const toolColumns = `t.name, t.description, t.input_schema, t.risk, t.enabled AND COALESCE(u.enabled, true), t.kind, t.title, t.review_state,
	COALESCE(t.upstream_id::text, ''), COALESCE(t.upstream_name, ''), COALESCE(` + ToolLiveHashSQL + `, '')`

// Tools is every tool a workspace has: the built-in ones and its own. An empty
// tenant gets the built-in ones only.
func (s *Store) Tools(ctx context.Context, tenant string) ([]Tool, error) {
	return s.tools(ctx, `t.tenant_id IS NULL OR t.tenant_id = $1`, tenant)
}

// TenantTools is a workspace's own tools, without the built-in ones.
func (s *Store) TenantTools(ctx context.Context, tenant string) ([]Tool, error) {
	if tenant == "" {
		return nil, ErrNoTenant
	}
	return s.tools(ctx, `t.tenant_id = $1`, tenant)
}

func (s *Store) tools(ctx context.Context, where, tenant string) ([]Tool, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+toolColumns+` FROM tools t LEFT JOIN mcp_upstreams u ON u.id = t.upstream_id WHERE `+where+` ORDER BY t.name`, tenant)
	if err != nil {
		return nil, fmt.Errorf("tools: %w", err)
	}
	defer rows.Close()
	out := []Tool{}
	for rows.Next() {
		var t Tool
		if err := rows.Scan(&t.Name, &t.Description, &t.InputSchema, &t.Risk, &t.Enabled, &t.Kind, &t.Title,
			&t.ReviewState, &t.UpstreamID, &t.UpstreamName, &t.LiveHash); err != nil {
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
// tool exists; otherwise ErrNotFound. Granting twice is a no-op, and only the
// grant that inserts writes a grant.add admin event.
func (s *Store) CreateGrant(ctx context.Context, tenant, agentID, tool string, by adminlog.Actor) (Grant, error) {
	if tenant == "" {
		return Grant{}, ErrNoTenant
	}
	if !validUUID(agentID) {
		return Grant{}, ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Grant{}, fmt.Errorf("create grant: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var g Grant
	var inserted bool
	// xmax is 0 on a row this statement inserted, and set on one it updated.
	err = tx.QueryRow(ctx, `
		INSERT INTO grants (tenant_id, agent_id, tool_name, created_by)
		SELECT a.tenant_id, a.id, t.name, $4
		FROM agents a, tools t
		WHERE a.id = $2::uuid AND a.tenant_id = $1 AND t.name = $3 AND (t.tenant_id IS NULL OR t.tenant_id = a.tenant_id)
		FOR KEY SHARE OF t
		ON CONFLICT (agent_id, tool_name) DO UPDATE SET tool_name = EXCLUDED.tool_name
		RETURNING agent_id, tool_name, created_by, created_at, xmax = 0`,
		tenant, agentID, tool, by.ID).Scan(&g.AgentID, &g.ToolName, &g.CreatedBy, &g.CreatedAt, &inserted)
	if errors.Is(err, errNoPoolRow) {
		return Grant{}, ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "22P02" { // not a uuid
		return Grant{}, ErrNotFound
	}
	if err != nil {
		return Grant{}, err
	}
	if inserted {
		if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.GrantAdd, adminlog.TargetAgent, g.AgentID,
			map[string]any{"tool": g.ToolName})); err != nil {
			return Grant{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Grant{}, fmt.Errorf("create grant: %w", err)
	}
	return g, nil
}

// DeleteGrant removes one grant and writes its grant.remove admin event.
func (s *Store) DeleteGrant(ctx context.Context, tenant, agentID, tool string, by adminlog.Actor) error {
	if tenant == "" {
		return ErrNoTenant
	}
	if !validUUID(agentID) {
		return ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("delete grant: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx,
		`DELETE FROM grants WHERE tenant_id = $1 AND agent_id = $2::uuid AND tool_name = $3`, tenant, agentID, tool)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.GrantRemove, adminlog.TargetAgent, agentID,
		map[string]any{"tool": tool})); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// GrantedTools is the set of enabled tools one agent may call. tools/list is
// built from it, and stage 3 asks HasGrant for the one tool being called.
func (s *Store) GrantedTools(ctx context.Context, tenant, agentID string) ([]string, error) {
	if !validUUID(agentID) {
		return []string{}, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT g.tool_name FROM grants g`+ToolJoin+`
		WHERE g.tenant_id = $1 AND g.agent_id = $2::uuid AND`+ToolUsable+`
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
		SELECT EXISTS (SELECT 1 FROM grants g`+ToolJoin+`
			JOIN agents a ON a.id = g.agent_id
		WHERE g.tenant_id = $1 AND g.agent_id = $2::uuid AND g.tool_name = $3
			AND`+ToolUsable+`AND a.revoked_at IS NULL)`,
		tenant, agentID, tool).Scan(&ok)
	return ok, err
}
