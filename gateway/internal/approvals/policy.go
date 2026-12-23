package approvals

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/pipeline"
	"github.com/samanx10/conduit/gateway/internal/store"
)

// Approval policies (CPR-08): per tool, and optionally per agent, whether
// stage 6 allows, holds or denies a call, how long a hold waits, and whether
// the agent's creator may approve it. The row for one agent wins over the
// row for every agent; with neither, the tool's risk decides.
//
// Stage 6 reads them on every call, so they are cached per tenant for
// cacheTTL and the cache is dropped on every write through this gateway.
// Another gateway sees a change within cacheTTL.

// DefaultPolicyCacheTTL is how stale another gateway's view of a policy may be.
const DefaultPolicyCacheTTL = 10 * time.Second

// maxCachedTenants bounds the cache; past it, it starts over.
const maxCachedTenants = 10000

// Policy is one approval_policies row as the API returns it.
type Policy struct {
	ID        string  `json:"id"`
	Tool      string  `json:"tool"`
	AgentID   *string `json:"agent_id"`
	AgentName *string `json:"agent_name"`
	Mode      string  `json:"mode"`
	// TTLSeconds is how long a held call waits; nil is the gateway default.
	TTLSeconds      *int      `json:"ttl_seconds"`
	RequireDistinct bool      `json:"require_distinct_from_creator"`
	UpdatedBy       string    `json:"updated_by"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// PolicyInput is a policy to set. AgentID "" means every agent.
type PolicyInput struct {
	Tool            string
	AgentID         string
	Mode            string
	TTLSeconds      *int
	RequireDistinct bool
}

var ErrBadPolicy = errors.New("bad policy")

type cachedPolicies struct {
	at   time.Time
	rows []policyRow
}

type policyRow struct {
	tool, agent, mode string
	ttl               time.Duration
}

type Policies struct {
	pool *pgxpool.Pool
	ttl  time.Duration

	mu    sync.Mutex
	cache map[string]cachedPolicies
	// dropped is when each tenant's cache was last invalidated: a read that
	// started before then may have seen the old rows and is not kept.
	dropped map[string]time.Time
}

func NewPolicies(pool *pgxpool.Pool, cacheTTL time.Duration) *Policies {
	if cacheTTL <= 0 {
		cacheTTL = DefaultPolicyCacheTTL
	}
	return &Policies{pool: pool, ttl: cacheTTL, cache: map[string]cachedPolicies{}, dropped: map[string]time.Time{}}
}

var _ pipeline.PolicySource = (*Policies)(nil)

// ForCall is stage 6's lookup (pipeline.PolicySource).
func (p *Policies) ForCall(ctx context.Context, tenant, tool, agentID string) (pipeline.Policy, bool, error) {
	rows, err := p.tenantRows(ctx, tenant)
	if err != nil {
		return pipeline.Policy{}, false, err
	}
	var any *policyRow
	for i := range rows {
		r := &rows[i]
		if r.tool != tool {
			continue
		}
		if r.agent == agentID && agentID != "" {
			return pipeline.Policy{Mode: r.mode, TTL: r.ttl}, true, nil
		}
		if r.agent == "" {
			any = r
		}
	}
	if any != nil {
		return pipeline.Policy{Mode: any.mode, TTL: any.ttl}, true, nil
	}
	return pipeline.Policy{}, false, nil
}

func (p *Policies) tenantRows(ctx context.Context, tenant string) ([]policyRow, error) {
	p.mu.Lock()
	c, ok := p.cache[tenant]
	p.mu.Unlock()
	if ok && time.Since(c.at) < p.ttl {
		return c.rows, nil
	}
	loaded := time.Now()
	rows, err := p.pool.Query(ctx, `
		SELECT tool_name, COALESCE(agent_id::text, ''), mode, COALESCE(ttl_seconds, 0)
		FROM approval_policies WHERE tenant_id = $1`, tenant)
	if err != nil {
		return nil, fmt.Errorf("approval policies: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (policyRow, error) {
		var pr policyRow
		var secs int
		err := r.Scan(&pr.tool, &pr.agent, &pr.mode, &secs)
		pr.ttl = time.Duration(secs) * time.Second
		return pr, err
	})
	if err != nil {
		return nil, fmt.Errorf("approval policies: %w", err)
	}
	p.mu.Lock()
	if len(p.cache) >= maxCachedTenants {
		p.cache = map[string]cachedPolicies{}
	}
	if len(p.dropped) >= maxCachedTenants {
		p.dropped = map[string]time.Time{}
		p.cache = map[string]cachedPolicies{}
	}
	// A write that invalidated while this read ran wins: keep the entry only
	// if nothing newer replaced it and no invalidation came after it started.
	cur, ok := p.cache[tenant]
	d, wasDropped := p.dropped[tenant]
	if (!ok || cur.at.Before(loaded)) && (!wasDropped || loaded.After(d)) {
		p.cache[tenant] = cachedPolicies{at: loaded, rows: out}
	}
	p.mu.Unlock()
	return out, nil
}

// Invalidate drops tenant's cached policies (after a write).
func (p *Policies) Invalidate(tenant string) {
	p.mu.Lock()
	delete(p.cache, tenant)
	p.dropped[tenant] = time.Now()
	p.mu.Unlock()
}

// RequireDistinct reports whether the policy for this call needs an approver
// other than the agent's creator. It reads the table, not the cache: a
// decision is rare and must see the latest rule.
func (p *Policies) RequireDistinct(ctx context.Context, tenant, tool, agentID string) (bool, error) {
	var need bool
	err := p.pool.QueryRow(ctx, `
		SELECT require_distinct_from_creator FROM approval_policies
		WHERE tenant_id = $1 AND tool_name = $2 AND (agent_id = $3::uuid OR agent_id IS NULL)
		ORDER BY agent_id IS NULL LIMIT 1`, tenant, tool, agentID).Scan(&need)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("approval policy: %w", err)
	}
	return need, nil
}

const policyColumns = `p.id::text, p.tool_name, p.agent_id::text, a.name, p.mode, p.ttl_seconds,
	p.require_distinct_from_creator, p.updated_by, p.updated_at`

const policyFrom = ` FROM approval_policies p LEFT JOIN agents a ON a.id = p.agent_id AND a.tenant_id = p.tenant_id`

func scanPolicy(row pgx.Row) (Policy, error) {
	var pol Policy
	err := row.Scan(&pol.ID, &pol.Tool, &pol.AgentID, &pol.AgentName, &pol.Mode, &pol.TTLSeconds,
		&pol.RequireDistinct, &pol.UpdatedBy, &pol.UpdatedAt)
	return pol, err
}

// List returns the tenant's policies, by tool, the every-agent row first.
func (p *Policies) List(ctx context.Context, tenant string) ([]Policy, error) {
	if tenant == "" {
		return nil, store.ErrNoTenant
	}
	rows, err := p.pool.Query(ctx, `SELECT `+policyColumns+policyFrom+` WHERE p.tenant_id = $1
		ORDER BY p.tool_name, p.agent_id IS NOT NULL, a.name, p.created_at`, tenant)
	if err != nil {
		return nil, fmt.Errorf("list policies: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Policy, error) { return scanPolicy(r) })
}

// Put sets the policy for (tool, agent), creating or replacing it, and logs
// the change (policy.set) in the same transaction.
func (p *Policies) Put(ctx context.Context, tenant string, in PolicyInput, by adminlog.Actor) (Policy, error) {
	if tenant == "" {
		return Policy{}, store.ErrNoTenant
	}
	switch in.Mode {
	case pipeline.PolicyAllow, pipeline.PolicyDeny:
		if in.TTLSeconds != nil || in.RequireDistinct {
			return Policy{}, fmt.Errorf("%w: a TTL and a second approver only apply to mode hold", ErrBadPolicy)
		}
	case pipeline.PolicyHold:
		if in.TTLSeconds != nil && (*in.TTLSeconds < 60 || *in.TTLSeconds > 30*24*3600) {
			return Policy{}, fmt.Errorf("%w: ttl_seconds must be between 60 and 2592000", ErrBadPolicy)
		}
	default:
		return Policy{}, fmt.Errorf("%w: mode must be allow, hold or deny", ErrBadPolicy)
	}
	var agent any
	if in.AgentID != "" {
		if !ValidID(in.AgentID) {
			return Policy{}, store.ErrNotFound
		}
		agent = in.AgentID
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return Policy{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if agent != nil {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agents WHERE id = $1::uuid AND tenant_id = $2)`,
			agent, tenant).Scan(&ok); err != nil {
			return Policy{}, err
		}
		if !ok {
			return Policy{}, store.ErrNotFound
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, $1) ON CONFLICT (id) DO NOTHING`, tenant); err != nil {
		return Policy{}, err
	}
	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO approval_policies (tenant_id, tool_name, agent_id, mode, ttl_seconds, require_distinct_from_creator, updated_by)
		VALUES ($1, $2, $3::uuid, $4, $5, $6, $7)
		ON CONFLICT (tenant_id, tool_name, agent_id) DO UPDATE SET
			mode = EXCLUDED.mode, ttl_seconds = EXCLUDED.ttl_seconds,
			require_distinct_from_creator = EXCLUDED.require_distinct_from_creator,
			updated_by = EXCLUDED.updated_by, updated_at = now()
		RETURNING id::text`,
		tenant, in.Tool, agent, in.Mode, in.TTLSeconds, in.RequireDistinct, by.ID).Scan(&id)
	if err != nil {
		return Policy{}, fmt.Errorf("set policy: %w", err)
	}
	detail := map[string]any{"tool": in.Tool, "agent_id": in.AgentID, "mode": in.Mode,
		"require_distinct_from_creator": in.RequireDistinct}
	if in.TTLSeconds != nil {
		detail["ttl_seconds"] = *in.TTLSeconds
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.PolicySet, adminlog.TargetPolicy, id, detail)); err != nil {
		return Policy{}, err
	}
	pol, err := scanPolicy(tx.QueryRow(ctx, `SELECT `+policyColumns+policyFrom+` WHERE p.id = $1::uuid`, id))
	if err != nil {
		return Policy{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Policy{}, err
	}
	p.Invalidate(tenant)
	return pol, nil
}

// Delete removes a policy: the tool's risk decides again. Logged as
// policy.set with removed=true.
func (p *Policies) Delete(ctx context.Context, tenant, id string, by adminlog.Actor) error {
	if tenant == "" {
		return store.ErrNoTenant
	}
	if !ValidID(id) {
		return store.ErrNotFound
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var tool string
	var agent *string
	err = tx.QueryRow(ctx, `DELETE FROM approval_policies WHERE id = $1::uuid AND tenant_id = $2
		RETURNING tool_name, agent_id::text`, id, tenant).Scan(&tool, &agent)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("delete policy: %w", err)
	}
	detail := map[string]any{"tool": tool, "removed": true}
	if agent != nil {
		detail["agent_id"] = *agent
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.PolicySet, adminlog.TargetPolicy, id, detail)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	p.Invalidate(tenant)
	return nil
}

var _ pipeline.PolicySource = (*Service)(nil)

// ForCall answers stage 6 from the service's policies (none until
// SetPolicies), so the pipeline needs no wiring of its own.
func (s *Service) ForCall(ctx context.Context, tenant, tool, agentID string) (pipeline.Policy, bool, error) {
	if s.policies == nil {
		return pipeline.Policy{}, false, nil
	}
	return s.policies.ForCall(ctx, tenant, tool, agentID)
}
