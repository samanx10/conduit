package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
)

// Agent lifecycle (Phase 8 W2): one-shot create with grants, rotation with an
// overlap window, rename and groups, grant sets, and last-seen times. Every
// change writes its admin event in its own transaction (contract K2).

var (
	// ErrAgentLimit is a create over the workspace's active-agent cap.
	ErrAgentLimit = errors.New("agent limit reached")
	// ErrAgentRevoked is a change that needs an active agent.
	ErrAgentRevoked = errors.New("agent revoked")
)

// UnknownToolError names a tool a create or grant set asked for that the
// registry does not have.
type UnknownToolError struct{ Tool string }

func (e UnknownToolError) Error() string { return "unknown tool " + strconv.Quote(e.Tool) }

// NewAgent is what CreateAgentWith inserts.
type NewAgent struct {
	// Name is used as is. When empty, NameBase is used, with "-2", "-3", ...
	// appended if an active agent already has that name.
	Name        string
	NameBase    string
	Description string
	Groups      []string
	ClientID    string
	SecretHash  string
	SecretAlg   string // "" means argon2id
	// Grants are given in the same transaction; an unknown tool fails the
	// whole create.
	Grants []string
	// Preset is recorded on the admin event (which preset the agent came from).
	Preset string
	// SamplePeople seeds the sample company's directory and accounts if the
	// workspace has none (lookup_user, reset_password samples).
	SamplePeople bool
	// MaxAgents caps the workspace's active agents; 0 means no cap.
	MaxAgents int
}

// CreateAgentWith inserts an agent, its grants and its admin events in one
// transaction: any failure leaves nothing behind.
func (s *Store) CreateAgentWith(ctx context.Context, tenant string, in NewAgent, by adminlog.Actor) (Agent, error) {
	if tenant == "" {
		return Agent{}, ErrNoTenant
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Agent{}, fmt.Errorf("create agent: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	a, err := s.CreateAgentTx(ctx, tx, tenant, in, by)
	if err != nil {
		return Agent{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Agent{}, fmt.Errorf("create agent: %w", err)
	}
	return a, nil
}

// CreateAgentTx is CreateAgentWith inside the caller's transaction (a config
// apply creates agents through it, with the same checks and admin events).
func (s *Store) CreateAgentTx(ctx context.Context, tx pgx.Tx, tenant string, in NewAgent, by adminlog.Actor) (Agent, error) {
	if tenant == "" {
		return Agent{}, ErrNoTenant
	}
	// One create at a time per workspace, so the cap and the name suffix are
	// decided on a stable count (agents has no tenants row to lock).
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('conduit:agents:' || $1, 0))`, tenant); err != nil {
		return Agent{}, fmt.Errorf("create agent: %w", err)
	}
	if in.MaxAgents > 0 {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM agents WHERE tenant_id = $1 AND revoked_at IS NULL`, tenant).Scan(&n); err != nil {
			return Agent{}, fmt.Errorf("count agents: %w", err)
		}
		if n >= in.MaxAgents {
			return Agent{}, ErrAgentLimit
		}
	}
	var err error
	name := in.Name
	if name == "" {
		if name, err = freeAgentName(ctx, tx, tenant, in.NameBase); err != nil {
			return Agent{}, err
		}
	}
	alg := in.SecretAlg
	if alg == "" {
		alg = "argon2id"
	}
	groups := in.Groups
	if groups == nil {
		groups = []string{}
	}
	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO agents (tenant_id, name, description, groups, client_id, secret_hash, secret_hash_alg, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id`, tenant, name, in.Description, groups, in.ClientID, in.SecretHash, alg, by.ID).Scan(&id)
	if err != nil {
		return Agent{}, fmt.Errorf("create agent: %w", err)
	}
	grants := dedupe(in.Grants)
	if err := checkTools(ctx, tx, tenant, grants); err != nil {
		return Agent{}, err
	}
	for _, tool := range grants {
		if _, err := tx.Exec(ctx, `
			INSERT INTO grants (tenant_id, agent_id, tool_name, created_by) VALUES ($1, $2::uuid, $3, $4)`,
			tenant, id, tool, by.ID); err != nil {
			return Agent{}, fmt.Errorf("grant %s: %w", tool, err)
		}
	}
	detail := map[string]any{"name": name, "client_id": in.ClientID}
	if in.Preset != "" {
		detail["preset"] = in.Preset
	}
	if len(groups) > 0 {
		detail["groups"] = groups
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.AgentCreate, adminlog.TargetAgent, id, detail)); err != nil {
		return Agent{}, err
	}
	if len(grants) > 0 {
		if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.GrantBatch, adminlog.TargetAgent, id,
			map[string]any{"added": grants, "removed": []string{}})); err != nil {
			return Agent{}, err
		}
	}
	if in.SamplePeople {
		if err := seedSample(ctx, tx, tenant, by); err != nil {
			return Agent{}, err
		}
	}
	a, err := scanAgent(tx.QueryRow(ctx, `SELECT `+agentColumns+` FROM agents a WHERE a.id = $1::uuid`, id))
	if err != nil {
		return Agent{}, fmt.Errorf("create agent: %w", err)
	}
	return a, nil
}

// freeAgentName is base, or base-N with the lowest N >= 2 that no active
// agent in the tenant uses.
func freeAgentName(ctx context.Context, tx pgx.Tx, tenant, base string) (string, error) {
	if base == "" {
		base = "agent"
	}
	rows, err := tx.Query(ctx, `
		SELECT name FROM agents
		WHERE tenant_id = $1 AND revoked_at IS NULL AND (name = $2 OR starts_with(name, $2 || '-'))`, tenant, base)
	if err != nil {
		return "", fmt.Errorf("agent names: %w", err)
	}
	taken, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", err
	}
	if !slices.Contains(taken, base) {
		return base, nil
	}
	for n := 2; ; n++ {
		candidate := base + "-" + strconv.Itoa(n)
		if !slices.Contains(taken, candidate) {
			return candidate, nil
		}
	}
}

func dedupe(in []string) []string {
	out := []string{}
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

// checkTools fails with UnknownToolError on the first name that is neither a
// built-in tool nor one of the tenant's own. It locks the rows until tx ends:
// a tool deleted meanwhile must not leave a grant behind (migration 00220).
func checkTools(ctx context.Context, tx pgx.Tx, tenant string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `
		SELECT name FROM tools WHERE name = ANY($1) AND (tenant_id IS NULL OR tenant_id = $2)
		ORDER BY name FOR KEY SHARE`, names, tenant)
	if err != nil {
		return fmt.Errorf("check tools: %w", err)
	}
	known, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, n := range names {
		if !slices.Contains(known, n) {
			return UnknownToolError{Tool: n}
		}
	}
	return nil
}

// lockAgent locks an agent of the tenant for a change and reports whether it
// is active. ErrNotFound for none.
func lockAgent(ctx context.Context, tx pgx.Tx, tenant, id string) (active bool, err error) {
	if !validUUID(id) {
		return false, ErrNotFound
	}
	err = tx.QueryRow(ctx, `SELECT revoked_at IS NULL FROM agents WHERE id = $2::uuid AND tenant_id = $1 FOR UPDATE`,
		tenant, id).Scan(&active)
	if errors.Is(err, errNoPoolRow) {
		return false, ErrNotFound
	}
	return active, err
}

func (s *Store) agentIn(ctx context.Context, tx pgx.Tx, id string) (Agent, error) {
	return scanAgent(tx.QueryRow(ctx, `SELECT `+agentColumns+` FROM agents a WHERE a.id = $1::uuid`, id))
}

// RotateSecret replaces an active agent's secret and keeps its id, grants and
// keys (audit CUX-15, XDX-11). For overlap the replaced secret still works at
// /oauth/token, so clients can switch without downtime; zero ends it at once.
// A rotation during an overlap drops the oldest secret: only one previous
// secret is ever kept.
func (s *Store) RotateSecret(ctx context.Context, tenant, id, secretHash, alg string, overlap time.Duration, by adminlog.Actor) (Agent, error) {
	if tenant == "" {
		return Agent{}, ErrNoTenant
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Agent{}, fmt.Errorf("rotate secret: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	active, err := lockAgent(ctx, tx, tenant, id)
	if err != nil {
		return Agent{}, err
	}
	if !active {
		return Agent{}, ErrAgentRevoked
	}
	if alg == "" {
		alg = "argon2id"
	}
	secs := int64(overlap / time.Second)
	if _, err := tx.Exec(ctx, `
		UPDATE agents SET
			prev_secret_hash = CASE WHEN $4 > 0 THEN secret_hash END,
			prev_secret_expires_at = CASE WHEN $4 > 0 THEN now() + make_interval(secs => $4) END,
			secret_hash = $2, secret_hash_alg = $3, secret_rotated_at = now()
		WHERE id = $1::uuid`, id, secretHash, alg, secs); err != nil {
		return Agent{}, fmt.Errorf("rotate secret: %w", err)
	}
	a, err := s.agentIn(ctx, tx, id)
	if err != nil {
		return Agent{}, err
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.AgentRotate, adminlog.TargetAgent, id,
		map[string]any{"name": a.Name, "overlap_seconds": secs})); err != nil {
		return Agent{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Agent{}, fmt.Errorf("rotate secret: %w", err)
	}
	return a, nil
}

// AgentPatch is a partial update; nil fields are left alone.
type AgentPatch struct {
	Name        *string
	Description *string
	Groups      *[]string
}

// UpdateAgent renames an agent, changes its description or its groups. A
// name or description change writes agent.rename, a groups change
// agent.groups; a patch that changes nothing writes nothing. Revoked agents
// can't be changed.
func (s *Store) UpdateAgent(ctx context.Context, tenant, id string, p AgentPatch, by adminlog.Actor) (Agent, error) {
	if tenant == "" {
		return Agent{}, ErrNoTenant
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Agent{}, fmt.Errorf("update agent: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	a, err := s.UpdateAgentTx(ctx, tx, tenant, id, p, by)
	if err != nil {
		return Agent{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Agent{}, fmt.Errorf("update agent: %w", err)
	}
	return a, nil
}

// UpdateAgentTx is UpdateAgent inside the caller's transaction.
func (s *Store) UpdateAgentTx(ctx context.Context, tx pgx.Tx, tenant, id string, p AgentPatch, by adminlog.Actor) (Agent, error) {
	active, err := lockAgent(ctx, tx, tenant, id)
	if err != nil {
		return Agent{}, err
	}
	if !active {
		return Agent{}, ErrAgentRevoked
	}
	before, err := s.agentIn(ctx, tx, id)
	if err != nil {
		return Agent{}, err
	}
	name, desc, groups := before.Name, before.Description, before.Groups
	if p.Name != nil {
		name = *p.Name
	}
	if p.Description != nil {
		desc = *p.Description
	}
	if p.Groups != nil {
		groups = *p.Groups
	}
	if _, err := tx.Exec(ctx, `UPDATE agents SET name = $2, description = $3, groups = $4 WHERE id = $1::uuid`,
		id, name, desc, groups); err != nil {
		return Agent{}, fmt.Errorf("update agent: %w", err)
	}
	if name != before.Name || desc != before.Description {
		detail := map[string]any{}
		if name != before.Name {
			detail["name"] = map[string]string{"from": before.Name, "to": name}
		}
		if desc != before.Description {
			detail["description_changed"] = true
		}
		if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.AgentRename, adminlog.TargetAgent, id, detail)); err != nil {
			return Agent{}, err
		}
	}
	if !slices.Equal(groups, before.Groups) {
		if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.AgentGroups, adminlog.TargetAgent, id,
			map[string]any{"name": name, "from": before.Groups, "to": groups})); err != nil {
			return Agent{}, err
		}
	}
	a, err := s.agentIn(ctx, tx, id)
	if err != nil {
		return Agent{}, err
	}
	return a, nil
}

// TokenIssued records a successful /oauth/token: last_token_at, at most once a
// minute, and the rehashed secret when the stored one was argon2id and a
// pepper is configured. The rehash only replaces the hash that was checked,
// so it can't undo a rotation that committed in between.
func (s *Store) TokenIssued(ctx context.Context, id string, last *time.Time, checked, rehash, alg string) error {
	if last == nil || time.Since(*last) >= time.Minute {
		if _, err := s.pool.Exec(ctx, `
			UPDATE agents SET last_token_at = now()
			WHERE id = $1::uuid AND (last_token_at IS NULL OR last_token_at < now() - interval '1 minute')`, id); err != nil {
			return fmt.Errorf("last_token_at: %w", err)
		}
	}
	if rehash == "" {
		return nil
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE agents SET secret_hash = $2, secret_hash_alg = $3 WHERE id = $1::uuid AND secret_hash = $4`,
		id, rehash, alg, checked); err != nil {
		return fmt.Errorf("rehash secret: %w", err)
	}
	return nil
}

// SetGrants makes an agent's grants exactly tools: adds the missing ones,
// removes the rest, and writes one grant.batch event naming both. An unknown
// tool fails the whole set.
func (s *Store) SetGrants(ctx context.Context, tenant, agentID string, tools []string, by adminlog.Actor) (added, removed []string, err error) {
	if tenant == "" {
		return nil, nil, ErrNoTenant
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("set grants: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if added, removed, err = s.SetGrantsTx(ctx, tx, tenant, agentID, tools, by); err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, fmt.Errorf("set grants: %w", err)
	}
	return added, removed, nil
}

// SetGrantsTx is SetGrants inside the caller's transaction.
func (s *Store) SetGrantsTx(ctx context.Context, tx pgx.Tx, tenant, agentID string, tools []string, by adminlog.Actor) (added, removed []string, err error) {
	if _, err := lockAgent(ctx, tx, tenant, agentID); err != nil {
		return nil, nil, err
	}
	want := dedupe(tools)
	if err := checkTools(ctx, tx, tenant, want); err != nil {
		return nil, nil, err
	}
	return applyGrants(ctx, tx, tenant, agentID, want, true, by)
}

// applyGrants adds want (and, when exact, removes every other grant) for one
// locked agent, and records grant.batch if anything changed.
func applyGrants(ctx context.Context, tx pgx.Tx, tenant, agentID string, want []string, exact bool, by adminlog.Actor) (added, removed []string, err error) {
	rows, err := tx.Query(ctx, `SELECT tool_name FROM grants WHERE tenant_id = $1 AND agent_id = $2::uuid`, tenant, agentID)
	if err != nil {
		return nil, nil, err
	}
	have, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, err
	}
	added, removed = []string{}, []string{}
	for _, t := range want {
		if !slices.Contains(have, t) {
			added = append(added, t)
		}
	}
	if exact {
		for _, t := range have {
			if !slices.Contains(want, t) {
				removed = append(removed, t)
			}
		}
	}
	sort.Strings(removed)
	for _, t := range added {
		if _, err := tx.Exec(ctx, `INSERT INTO grants (tenant_id, agent_id, tool_name, created_by) VALUES ($1, $2::uuid, $3, $4)`,
			tenant, agentID, t, by.ID); err != nil {
			return nil, nil, fmt.Errorf("grant %s: %w", t, err)
		}
	}
	if len(removed) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM grants WHERE tenant_id = $1 AND agent_id = $2::uuid AND tool_name = ANY($3)`,
			tenant, agentID, removed); err != nil {
			return nil, nil, fmt.Errorf("remove grants: %w", err)
		}
	}
	if len(added)+len(removed) > 0 {
		if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.GrantBatch, adminlog.TargetAgent, agentID,
			map[string]any{"added": added, "removed": removed})); err != nil {
			return nil, nil, err
		}
	}
	return added, removed, nil
}

// GrantChange is one cell of a batch: grant (Grant true) or remove a tool.
type GrantChange struct {
	AgentID string `json:"agent_id"`
	Tool    string `json:"tool"`
	Grant   bool   `json:"grant"`
}

// AgentGrantDiff is what a batch changed for one agent.
type AgentGrantDiff struct {
	AgentID string   `json:"agent_id"`
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
}

// BatchGrants applies many grant changes across agents in one transaction
// (the Grants page's row and column menus). Every agent must be in the
// tenant and every tool must exist, or nothing changes. One grant.batch
// event per agent that changed.
func (s *Store) BatchGrants(ctx context.Context, tenant string, changes []GrantChange, by adminlog.Actor) ([]AgentGrantDiff, error) {
	if tenant == "" {
		return nil, ErrNoTenant
	}
	type plan struct{ add, remove []string }
	byAgent := map[string]*plan{}
	order := []string{}
	tools := []string{}
	for _, c := range changes {
		p, ok := byAgent[c.AgentID]
		if !ok {
			p = &plan{}
			byAgent[c.AgentID] = p
			order = append(order, c.AgentID)
		}
		if c.Grant {
			p.add = append(p.add, c.Tool)
			p.remove = slices.DeleteFunc(p.remove, func(t string) bool { return t == c.Tool })
		} else {
			p.remove = append(p.remove, c.Tool)
			p.add = slices.DeleteFunc(p.add, func(t string) bool { return t == c.Tool })
		}
		tools = append(tools, c.Tool)
	}
	sort.Strings(order) // lock agents in a fixed order: no deadlock between two batches
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("batch grants: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := checkTools(ctx, tx, tenant, dedupe(tools)); err != nil {
		return nil, err
	}
	out := []AgentGrantDiff{}
	for _, agentID := range order {
		if _, err := lockAgent(ctx, tx, tenant, agentID); err != nil {
			return nil, err
		}
		p := byAgent[agentID]
		added := []string{}
		for _, t := range dedupe(p.add) {
			tag, err := tx.Exec(ctx, `
				INSERT INTO grants (tenant_id, agent_id, tool_name, created_by) VALUES ($1, $2::uuid, $3, $4)
				ON CONFLICT (agent_id, tool_name) DO NOTHING`, tenant, agentID, t, by.ID)
			if err != nil {
				return nil, fmt.Errorf("grant %s: %w", t, err)
			}
			if tag.RowsAffected() == 1 {
				added = append(added, t)
			}
		}
		removed := []string{}
		if rm := dedupe(p.remove); len(rm) > 0 {
			rows, err := tx.Query(ctx, `
				DELETE FROM grants WHERE tenant_id = $1 AND agent_id = $2::uuid AND tool_name = ANY($3)
				RETURNING tool_name`, tenant, agentID, rm)
			if err != nil {
				return nil, err
			}
			if removed, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
				return nil, err
			}
			sort.Strings(removed)
		}
		if len(added)+len(removed) == 0 {
			continue
		}
		if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.GrantBatch, adminlog.TargetAgent, agentID,
			map[string]any{"added": added, "removed": removed})); err != nil {
			return nil, err
		}
		out = append(out, AgentGrantDiff{AgentID: agentID, Added: added, Removed: removed})
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("batch grants: %w", err)
	}
	return out, nil
}
