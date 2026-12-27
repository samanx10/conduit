package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
)

// Config as code (Phase 10, ADR-011). An agent or approval policy applied
// from a file carries a marker (managed_by): its key in the file, where the
// file came from, and its spec as last applied. The dashboard can still edit
// it; what differs from the marker's spec is drift, computed when the
// resource is read, and the next apply puts the file's values back.

// Source is where an applied file came from, as the CLI reported it. Every
// field is optional.
type Source struct {
	Repo   string `json:"repo,omitempty"`
	Path   string `json:"path,omitempty"`
	Commit string `json:"commit,omitempty"`
	Dirty  *bool  `json:"dirty,omitempty"`
}

// Marker is the managed_by column of agents and approval_policies.
type Marker struct {
	Key       string    `json:"key"`
	Source    *Source   `json:"source"`
	AppliedAt time.Time `json:"applied_at"`
	// AppliedBy is a user id or "apikey:<id>", never an email.
	AppliedBy string `json:"applied_by"`
	// Spec is the resource's canonical spec as last applied (AgentSpec for
	// an agent, approvals.PolicySpec for a policy).
	Spec json.RawMessage `json:"spec"`
}

// Managed is what the API shows of a marker. Drift names the fields changed
// outside the file since the last apply; it is empty, never null, in sync.
type Managed struct {
	Key       string    `json:"key"`
	Source    *Source   `json:"source"`
	AppliedAt time.Time `json:"applied_at"`
	Drift     []string  `json:"drift"`
}

// View is the marker as the API shows it, with drift.
func (m *Marker) View(drift []string) *Managed {
	if drift == nil {
		drift = []string{}
	}
	return &Managed{Key: m.Key, Source: m.Source, AppliedAt: m.AppliedAt, Drift: drift}
}

// ParseMarker reads a managed_by value; nil for SQL NULL.
func ParseMarker(raw []byte) (*Marker, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var m Marker
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("managed_by: %w", err)
	}
	return &m, nil
}

// AgentSpec is an agent's configuration in canonical form: what a file sets
// and what drift compares. Grants and groups are sorted and deduplicated.
type AgentSpec struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Grants      []string `json:"grants"`
	Groups      []string `json:"groups"`
}

// AgentSpecFields are the fields of AgentSpec, in the order drift lists them.
var AgentSpecFields = []string{"name", "description", "grants", "groups"}

// Canonical sorts and deduplicates the lists, and makes nil lists empty.
func (s AgentSpec) Canonical() AgentSpec {
	s.Grants, s.Groups = sortedSet(s.Grants), sortedSet(s.Groups)
	return s
}

// Diff names the fields where s and other differ, in AgentSpecFields order.
func (s AgentSpec) Diff(other AgentSpec) []string {
	a, b := s.Canonical(), other.Canonical()
	out := []string{}
	if a.Name != b.Name {
		out = append(out, "name")
	}
	if a.Description != b.Description {
		out = append(out, "description")
	}
	if !slices.Equal(a.Grants, b.Grants) {
		out = append(out, "grants")
	}
	if !slices.Equal(a.Groups, b.Groups) {
		out = append(out, "groups")
	}
	return out
}

func sortedSet(in []string) []string {
	out := slices.Clone(in)
	if out == nil {
		out = []string{}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Spec is the agent's current configuration in canonical form.
func (a Agent) Spec() AgentSpec {
	return AgentSpec{Name: a.Name, Description: a.Description, Grants: a.Grants, Groups: a.Groups}.Canonical()
}

// setMarker fills ConfigKey, Marker and Managed from the scanned columns. A
// marker whose spec can't be read (never written by this gateway) shows
// every field as drifted, so the next apply rewrites it.
func (a *Agent) setMarker(key *string, raw []byte) error {
	m, err := ParseMarker(raw)
	if err != nil || m == nil {
		return err
	}
	if key != nil {
		a.ConfigKey = *key
	}
	a.Marker = m
	var applied AgentSpec
	if err := json.Unmarshal(m.Spec, &applied); err != nil {
		a.Managed = m.View(slices.Clone(AgentSpecFields))
		return nil
	}
	a.Managed = m.View(a.Spec().Diff(applied))
	return nil
}

// ActiveAgents lists a tenant's agents that are not revoked, oldest first,
// with their markers: the state a config plan starts from.
func (s *Store) ActiveAgents(ctx context.Context, tenant string) ([]Agent, error) {
	if tenant == "" {
		return nil, ErrNoTenant
	}
	return activeAgents(ctx, s.pool, tenant)
}

// Querier is what reads a config plan's state: the pool, or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ActiveAgentsIn is ActiveAgents through q, inside a config apply's
// transaction. It locks nothing: the apply locks only the rows it changes
// (LockAgentsTx), so live traffic on the others never waits for it.
func (s *Store) ActiveAgentsIn(ctx context.Context, q Querier, tenant string) ([]Agent, error) {
	if tenant == "" {
		return nil, ErrNoTenant
	}
	return activeAgents(ctx, q, tenant)
}

func activeAgents(ctx context.Context, q Querier, tenant string) ([]Agent, error) {
	rows, err := q.Query(ctx, `SELECT `+agentColumns+` FROM agents a
		WHERE a.tenant_id = $1 AND a.revoked_at IS NULL ORDER BY a.created_at, a.id`, tenant)
	if err != nil {
		return nil, fmt.Errorf("active agents: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Agent, error) { return scanAgent(row) })
}

// LockAgentsTx locks the tenant's agents with these ids FOR UPDATE, in id
// order (so two lockers never wait on each other in a cycle), until tx ends.
// Ids that aren't the tenant's are skipped: the plan made after locking
// tells what changed.
func (s *Store) LockAgentsTx(ctx context.Context, tx pgx.Tx, tenant string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM agents WHERE tenant_id = $1 AND id = ANY($2::uuid[])
		ORDER BY id FOR UPDATE`, tenant, ids); err != nil {
		return fmt.Errorf("lock agents: %w", err)
	}
	return nil
}

// RevokedKeysIn is, for each config key a revoked agent had, when the last
// one with it was revoked. A file that still lists such a key creates a new
// agent, and the plan says so.
func (s *Store) RevokedKeysIn(ctx context.Context, q Querier, tenant string) (map[string]time.Time, error) {
	if tenant == "" {
		return nil, ErrNoTenant
	}
	rows, err := q.Query(ctx, `SELECT config_key, max(revoked_at) FROM agents
		WHERE tenant_id = $1 AND revoked_at IS NOT NULL AND config_key IS NOT NULL GROUP BY config_key`, tenant)
	if err != nil {
		return nil, fmt.Errorf("revoked keys: %w", err)
	}
	out := map[string]time.Time{}
	var key string
	var at time.Time
	_, err = pgx.ForEachRow(rows, []any{&key, &at}, func() error {
		out[key] = at
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("revoked keys: %w", err)
	}
	return out, nil
}

// RevokedAgentKeysIn is, for each agent among ids that is revoked and was
// managed in code, the key it had. A plan uses it to tell an adopt whose
// agent its key managed until a revoke from one it can't do.
func (s *Store) RevokedAgentKeysIn(ctx context.Context, q Querier, tenant string, ids []string) (map[string]string, error) {
	if tenant == "" {
		return nil, ErrNoTenant
	}
	out := map[string]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `SELECT id::text, config_key FROM agents
		WHERE tenant_id = $1 AND id = ANY($2::uuid[]) AND revoked_at IS NOT NULL AND config_key IS NOT NULL`, tenant, ids)
	if err != nil {
		return nil, fmt.Errorf("revoked agent keys: %w", err)
	}
	var id, key string
	_, err = pgx.ForEachRow(rows, []any{&id, &key}, func() error {
		out[id] = key
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("revoked agent keys: %w", err)
	}
	return out, nil
}

// MarkAgentTx makes a locked, active agent managed in code under key, with
// marker m (whose Key must be key). It writes no admin event: the change it
// belongs to has its own, and the apply writes config.apply.
func (s *Store) MarkAgentTx(ctx context.Context, tx pgx.Tx, tenant, id string, m Marker) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("mark agent: %w", err)
	}
	tag, err := tx.Exec(ctx, `UPDATE agents SET config_key = $3, managed_by = $4
		WHERE id = $2::uuid AND tenant_id = $1 AND revoked_at IS NULL`, tenant, id, m.Key, raw)
	if err != nil {
		return fmt.Errorf("mark agent: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ErrNotManaged is "stop managing" on a resource no file manages.
var ErrNotManaged = errors.New("not managed in code")

// UnmanageAgent clears an agent's marker ("Stop managing in code"): the
// dashboard owns it again and the next apply would adopt or create it anew.
// Writes agent.unmanage. ErrNotManaged when there is no marker.
func (s *Store) UnmanageAgent(ctx context.Context, tenant, id string, by adminlog.Actor) (Agent, error) {
	if tenant == "" {
		return Agent{}, ErrNoTenant
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Agent{}, fmt.Errorf("unmanage agent: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := lockAgent(ctx, tx, tenant, id); err != nil {
		return Agent{}, err
	}
	before, err := s.agentIn(ctx, tx, id)
	if err != nil {
		return Agent{}, err
	}
	if before.Marker == nil {
		return Agent{}, ErrNotManaged
	}
	if _, err := tx.Exec(ctx, `UPDATE agents SET config_key = NULL, managed_by = NULL WHERE id = $1::uuid`, id); err != nil {
		return Agent{}, fmt.Errorf("unmanage agent: %w", err)
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.AgentUnmanage, adminlog.TargetAgent, id,
		map[string]any{"name": before.Name, "key": before.ConfigKey})); err != nil {
		return Agent{}, err
	}
	a, err := s.agentIn(ctx, tx, id)
	if err != nil {
		return Agent{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Agent{}, fmt.Errorf("unmanage agent: %w", err)
	}
	return a, nil
}

// LockConfig serialises config applies in a workspace, and takes the same
// lock as an agent create first, so an apply and a dashboard create queue
// rather than deadlock. Held until tx ends.
func LockConfig(ctx context.Context, tx pgx.Tx, tenant string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('conduit:config:' || $1, 0)),
		pg_advisory_xact_lock(hashtextextended('conduit:agents:' || $1, 0))`, tenant); err != nil {
		return fmt.Errorf("lock config: %w", err)
	}
	return nil
}
