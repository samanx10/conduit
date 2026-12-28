package manifest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/upstream"
)

// Applier plans and applies manifests in a workspace.
type Applier struct {
	Store    *store.Store
	Policies *approvals.Policies
	// Servers is nil when MCP servers are switched off.
	Servers *upstream.Service
	// NewSecret mints a client id and secret and hashes the secret, exactly
	// as POST /v1/agents does (the server's hasher and its concurrency cap).
	NewSecret func(ctx context.Context) (clientID, secret, hash, alg string, err error)
	// Now is the clock for markers' applied_at (nil: time.Now).
	Now func() time.Time
}

// Options are one apply's settings.
type Options struct {
	Prune bool
	// IfMatch is the plan_id the caller reviewed; "" applies whatever the
	// plan is now.
	IfMatch string
	By      adminlog.Actor
	Rules   Rules
}

// Created is a new agent's credentials. They leave the gateway once, in the
// apply response, and are never stored, logged or audited.
type Created struct {
	Key          string
	AgentID      string
	ClientID     string
	ClientSecret string
	MCPKey       string
}

// Result is an applied plan: every change's id is filled in.
type Result struct {
	*Plan
	Created []Created
	// Sync is the servers to read and Removed the ones to clean up after,
	// now that the apply has committed: it makes no network calls itself.
	Sync    []string
	Removed []upstream.Removed
}

// Plan reads the workspace and plans d against it. Nothing is locked or written.
func (ap *Applier) Plan(ctx context.Context, tenant string, d *Desired, prune bool, rules Rules) (*Plan, error) {
	st, err := ap.state(ctx, ap.Store.Pool(), tenant, d)
	if err != nil {
		return nil, err
	}
	return Compute(d, st, prune, rules)
}

// state reads what a plan of d starts from, through q (the pool, or a
// transaction).
func (ap *Applier) state(ctx context.Context, q store.Querier, tenant string, d *Desired) (State, error) {
	agents, err := ap.Store.ActiveAgentsIn(ctx, q, tenant)
	if err != nil {
		return State{}, err
	}
	pols, err := ap.Policies.ListIn(ctx, q, tenant)
	if err != nil {
		return State{}, err
	}
	revoked, err := ap.Store.RevokedKeysIn(ctx, q, tenant)
	if err != nil {
		return State{}, err
	}
	var ids []string
	for _, w := range d.Agents {
		if w.Adopt != "" {
			ids = append(ids, w.Adopt)
		}
	}
	adopts, err := ap.Store.RevokedAgentKeysIn(ctx, q, tenant, ids)
	if err != nil {
		return State{}, err
	}
	var servers []upstream.Current
	if ap.Servers != nil {
		if servers, err = ap.Servers.CurrentIn(ctx, q, tenant); err != nil {
			return State{}, err
		}
	}
	return State{Servers: servers, Agents: agents, Policies: pols, Revoked: revoked, RevokedAdopts: adopts}, nil
}

// lockAttempts bounds how often Apply plans again when dashboard edits keep
// moving the resources it is about to change.
const lockAttempts = 3

func stale(plan *Plan, detail string) *Error {
	e := refuse(http.StatusConflict, "plan_stale", "", detail)
	e.Plan = plan
	return e
}

// Apply makes the plan of d in one transaction, through the same store and
// approvals functions the dashboard's routes use: the same checks, side
// effects and admin events, plus one config.apply event. Any error leaves
// nothing changed. A plan with nothing to do writes nothing at all.
//
// Locks are kept small, because agents serve live traffic while an apply
// runs (a token request writes agents.last_token_at): new agents' secrets
// are minted and hashed before the transaction starts, and inside it only
// the rows the plan changes are locked, never the whole workspace. The
// config lock queues applies (and agent creates); the plan is made again
// after the locks are taken, and made again from the start if a dashboard
// edit moved it in between.
func (ap *Applier) Apply(ctx context.Context, tenant string, d *Desired, o Options) (*Result, error) {
	if tenant == "" {
		return nil, store.ErrNoTenant
	}
	draft, err := ap.Plan(ctx, tenant, d, o.Prune, o.Rules)
	if err != nil {
		return nil, err
	}
	if o.IfMatch != "" && o.IfMatch != draft.PlanID {
		return nil, stale(draft, "The workspace changed since that plan. Review the new plan in this response and apply it instead.")
	}
	if err := unimported(d, o.Rules); err != nil {
		return nil, err
	}
	if draft.Summary.Changed() == 0 {
		return &Result{Plan: draft, Created: []Created{}}, nil
	}
	secrets := make([]secret, 0, len(d.Agents))
	for range draft.agentCreates() {
		sec, err := ap.mint(ctx)
		if err != nil {
			return nil, err
		}
		secrets = append(secrets, sec)
	}

	tx, err := ap.Store.Pool().Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("config apply: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := store.LockConfig(ctx, tx, tenant); err != nil {
		return nil, err
	}
	plan, err := ap.lockedPlan(ctx, tx, tenant, d, o)
	if err != nil {
		return nil, err
	}
	if o.IfMatch != "" && o.IfMatch != plan.PlanID {
		return nil, stale(plan, "The workspace changed since that plan. Review the new plan in this response and apply it instead.")
	}
	res := &Result{Plan: plan, Created: []Created{}}
	if plan.Summary.Changed() == 0 {
		return res, nil
	}

	now := time.Now
	if ap.Now != nil {
		now = ap.Now
	}
	at := now().UTC().Truncate(time.Second)
	mark := func(key string, spec any) (store.Marker, error) {
		raw, err := json.Marshal(spec)
		return store.Marker{Key: key, Source: d.Source, AppliedAt: at, AppliedBy: o.By.ID, Spec: raw}, err
	}

	if err := ap.applyServers(ctx, tx, tenant, plan, res, o, mark); err != nil {
		return nil, err
	}

	// Agents: revoke what prune removes first, so it frees room under the
	// workspace's agent cap, then create, update and adopt.
	for _, s := range plan.steps {
		c := &plan.Changes[s.change]
		if c.Kind == KindAgent && c.Action == ActionDelete {
			if _, err := ap.Store.RevokeAgentTx(ctx, tx, tenant, s.cur.ID, o.By); err != nil {
				return nil, err
			}
		}
	}
	newIDs := map[string]string{}
	for _, s := range plan.steps {
		c := &plan.Changes[s.change]
		if c.Kind != KindAgent {
			continue
		}
		switch c.Action {
		case ActionCreate:
			var sec secret
			if len(secrets) > 0 {
				sec, secrets = secrets[0], secrets[1:]
			} else if sec, err = ap.mint(ctx); err != nil {
				// More creates than planned before the locks: rare (an
				// agent revoked in between), and hashed here instead.
				return nil, err
			}
			cr, err := ap.createAgent(ctx, tx, tenant, s.agent, sec, o, mark)
			if err != nil {
				return nil, err
			}
			res.Created = append(res.Created, cr)
			newIDs[cr.Key] = cr.AgentID
			c.ID = &cr.AgentID
		case ActionUpdate, ActionAdopt:
			if err := ap.changeAgent(ctx, tx, tenant, s, c, o, mark); err != nil {
				return nil, err
			}
		}
	}

	// Policies: removals first, then the rest, each through PUT /v1/policies' code.
	for _, s := range plan.steps {
		c := &plan.Changes[s.change]
		if c.Kind == KindPolicy && c.Action == ActionDelete {
			if err := ap.Policies.DeleteTx(ctx, tx, tenant, s.pol.ID, o.By); err != nil {
				return nil, err
			}
		}
	}
	for _, s := range plan.steps {
		c := &plan.Changes[s.change]
		if c.Kind != KindPolicy || c.Action == ActionDelete || c.Action == ActionNoop {
			continue
		}
		w := s.policy
		id := ""
		if s.pol != nil {
			id = s.pol.ID
		}
		if c.Action == ActionCreate || len(c.Fields) > 0 {
			agentID := s.agentID
			if s.newAgent != "" {
				agentID = newIDs[s.newAgent]
			}
			pol, err := ap.Policies.PutTx(ctx, tx, tenant, approvals.PolicyInput{Tool: w.Spec.Tool, AgentID: agentID,
				Mode: w.Spec.Mode, TTLSeconds: w.Spec.TTLSeconds, RequireDistinct: w.Spec.RequireDistinct}, o.By)
			if err != nil {
				return nil, applyError(err, w.Path)
			}
			id = pol.ID
		}
		m, err := mark(c.Key, w.Spec)
		if err != nil {
			return nil, err
		}
		if err := ap.Policies.MarkTx(ctx, tx, tenant, id, m); err != nil {
			return nil, err
		}
		c.ID = &id
	}

	// Which resources changed, so the log answers "since when does a file
	// manage this agent": adopting writes no event of its own.
	changed := []map[string]any{}
	for _, c := range plan.Changes {
		if c.Action != ActionNoop {
			changed = append(changed, map[string]any{"kind": c.Kind, "key": c.Key, "id": deref(c.ID), "action": c.Action})
		}
	}
	detail := map[string]any{"plan_id": plan.PlanID, "prune": o.Prune, "create": plan.Summary.Create,
		"update": plan.Summary.Update, "adopt": plan.Summary.Adopt, "delete": plan.Summary.Delete, "noop": plan.Summary.Noop,
		"changes": changed}
	if d.Source != nil {
		detail["source"] = d.Source
	}
	if err := adminlog.Record(ctx, tx, o.By.For(tenant, adminlog.ConfigApply, adminlog.TargetWorkspace, tenant, detail)); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("config apply: %w", err)
	}
	ap.Policies.Invalidate(tenant)
	if ap.Servers != nil && ap.Servers.Changed != nil {
		ap.Servers.Changed(tenant)
	}
	return res, nil
}

// applyServers removes, connects and changes the plan's servers, and makes
// the reviews read_only asks for.
func (ap *Applier) applyServers(ctx context.Context, tx pgx.Tx, tenant string, plan *Plan, res *Result, o Options, mark markFunc) error {
	for _, s := range plan.steps {
		c := &plan.Changes[s.change]
		if c.Kind == KindServer && c.Action == ActionDelete {
			gone, err := ap.Servers.DeleteTx(ctx, tx, tenant, s.srv.ID, o.By)
			if err != nil {
				return err
			}
			res.Removed = append(res.Removed, gone)
		}
	}
	for _, s := range plan.steps {
		c := &plan.Changes[s.change]
		if c.Kind != KindServer || c.Action == ActionDelete || c.Action == ActionNoop {
			continue
		}
		var id string
		if c.Action == ActionCreate {
			var err error
			if id, err = ap.Servers.CreateTx(ctx, tx, tenant, s.server.Key, s.server.Spec, o.By); err != nil {
				return applyError(err, "servers."+s.server.Key)
			}
			c.ID = &id
			res.Sync = append(res.Sync, id)
		} else {
			id = s.srv.ID
			var fields []string
			for _, f := range c.Fields {
				if f.Field != "read_only" {
					fields = append(fields, f.Field)
				}
			}
			if len(fields) > 0 {
				if err := ap.Servers.UpdateTx(ctx, tx, tenant, *s.srv, s.server.Spec, fields, o.By); err != nil {
					return applyError(err, "servers."+s.server.Key)
				}
				if slices.Contains(fields, "url") || slices.Contains(fields, "auth") {
					res.Sync = append(res.Sync, id)
				}
			}
			if len(s.reviews) > 0 {
				if err := ap.Servers.ReviewTx(ctx, tx, tenant, id, s.reviews, o.By); err != nil {
					return applyError(err, "servers."+s.server.Key+".read_only")
				}
			}
		}
		m, err := mark(c.Key, s.server.Spec)
		if err != nil {
			return err
		}
		if err := ap.Servers.MarkTx(ctx, tx, tenant, id, m); err != nil {
			return err
		}
	}
	return nil
}

// lockedPlan plans d inside tx and locks the agent and policy rows the plan
// changes. A dashboard edit can land between reading and locking, so it
// plans again once they are locked; if that plan differs, it starts over.
func (ap *Applier) lockedPlan(ctx context.Context, tx pgx.Tx, tenant string, d *Desired, o Options) (*Plan, error) {
	var plan *Plan
	for range lockAttempts {
		st, err := ap.state(ctx, tx, tenant, d)
		if err != nil {
			return nil, err
		}
		first, err := Compute(d, st, o.Prune, o.Rules)
		if err != nil {
			return nil, err
		}
		var servers, agents, pols []string
		for _, s := range first.steps {
			if first.Changes[s.change].Action == ActionNoop {
				continue
			}
			if s.srv != nil {
				servers = append(servers, s.srv.ID)
			}
			if s.cur != nil {
				agents = append(agents, s.cur.ID)
			}
			if s.pol != nil {
				pols = append(pols, s.pol.ID)
			}
		}
		if len(servers) > 0 {
			if err := ap.Servers.LockTx(ctx, tx, tenant, servers); err != nil {
				return nil, err
			}
		}
		if err := ap.Store.LockAgentsTx(ctx, tx, tenant, agents); err != nil {
			return nil, err
		}
		if err := ap.Policies.LockTx(ctx, tx, tenant, pols); err != nil {
			return nil, err
		}
		if st, err = ap.state(ctx, tx, tenant, d); err != nil {
			return nil, err
		}
		if plan, err = Compute(d, st, o.Prune, o.Rules); err != nil {
			return nil, err
		}
		if plan.PlanID == first.PlanID {
			return plan, nil
		}
	}
	return nil, stale(plan, "The workspace kept changing while this apply ran, so nothing was applied. Review the new plan in this response and apply it again.")
}

// agentCreates is how many agents the plan creates (each needs a secret).
func (p *Plan) agentCreates() int {
	n := 0
	for _, c := range p.Changes {
		if c.Kind == KindAgent && c.Action == ActionCreate {
			n++
		}
	}
	return n
}

// secret is a new agent's client id and secret, with the secret's hash.
type secret struct{ clientID, secret, hash, alg string }

func (ap *Applier) mint(ctx context.Context) (secret, error) {
	var s secret
	var err error
	s.clientID, s.secret, s.hash, s.alg, err = ap.NewSecret(ctx)
	return s, err
}

type markFunc func(key string, spec any) (store.Marker, error)

// createAgent is POST /v1/agents for one file agent, with a secret minted
// before the transaction: the agent, its grants and admin events, the sample
// people, then the marker and the MCP key.
func (ap *Applier) createAgent(ctx context.Context, tx pgx.Tx, tenant string, w *AgentWant, sec secret, o Options, mark markFunc) (Created, error) {
	a, err := ap.Store.CreateAgentTx(ctx, tx, tenant, store.NewAgent{
		Name: w.Spec.Name, Description: w.Spec.Description, Groups: w.Spec.Groups, Grants: w.Spec.Grants,
		ClientID: sec.clientID, SecretHash: sec.hash, SecretAlg: sec.alg, Preset: w.Preset, SamplePeople: w.SamplePeople,
		MaxAgents: o.Rules.MaxAgents,
	}, o.By)
	if err != nil {
		return Created{}, applyError(err, "agents."+w.Key)
	}
	m, err := mark(w.Key, w.Spec)
	if err != nil {
		return Created{}, err
	}
	if err := ap.Store.MarkAgentTx(ctx, tx, tenant, a.ID, m); err != nil {
		return Created{}, err
	}
	cr := Created{Key: w.Key, AgentID: a.ID, ClientID: a.ClientID, ClientSecret: sec.secret}
	if w.MCPKey != nil {
		k, err := auth.NewMCPKey()
		if err != nil {
			return Created{}, err
		}
		name := w.MCPKey.Name
		if name == "" {
			name = "Created with the agent"
		}
		if _, err := ap.Store.CreateMCPKeyTx(ctx, tx, tenant, a.ID, store.NewMCPKeyRow{
			ID: k.ID, Name: name, Hash: k.Hash, Last4: k.Last4,
			ExpiresAt: time.Now().Add(w.MCPKey.TTL(o.Rules)),
		}, o.By); err != nil {
			return Created{}, applyError(err, "agents."+w.Key+".mcp_key")
		}
		cr.MCPKey = k.Key
	}
	return cr, nil
}

// changeAgent updates or adopts one agent with the dashboard's PATCH and
// PUT .../grants code, only for the fields that differ, then marks it.
func (ap *Applier) changeAgent(ctx context.Context, tx pgx.Tx, tenant string, s step, c *Change, o Options, mark markFunc) error {
	w := s.agent
	patch, patched, grants := store.AgentPatch{}, false, false
	for _, f := range c.Fields {
		switch f.Field {
		case "name":
			patch.Name, patched = &w.Spec.Name, true
		case "description":
			patch.Description, patched = &w.Spec.Description, true
		case "groups":
			patch.Groups, patched = &w.Spec.Groups, true
		case "grants":
			grants = true
		}
	}
	if patched {
		if _, err := ap.Store.UpdateAgentTx(ctx, tx, tenant, s.cur.ID, patch, o.By); err != nil {
			return applyError(err, "agents."+w.Key)
		}
	}
	if grants {
		if _, _, err := ap.Store.SetGrantsTx(ctx, tx, tenant, s.cur.ID, w.Spec.Grants, o.By); err != nil {
			return applyError(err, "agents."+w.Key+".grants")
		}
	}
	m, err := mark(w.Key, w.Spec)
	if err != nil {
		return err
	}
	return ap.Store.MarkAgentTx(ctx, tx, tenant, s.cur.ID, m)
}

// applyError turns a store refusal into the API's shape; anything else is a
// server error and passes through.
func applyError(err error, path string) error {
	var unknown store.UnknownToolError
	switch {
	case errors.Is(err, store.ErrAgentLimit):
		return refuse(http.StatusConflict, "agent_limit", path,
			"This workspace already has as many active agents as it can have. Revoke some first, or apply with prune.")
	case errors.As(err, &unknown):
		return refuse(http.StatusBadRequest, "unknown_tool", path, fmt.Sprintf("No tool named %s.", quoted(unknown.Tool)))
	case errors.Is(err, upstream.ErrLimit):
		return refuse(http.StatusConflict, "server_limit", path,
			"This workspace already has as many MCP servers as it may. Remove one first.")
	case errors.Is(err, approvals.ErrBadPolicy):
		return refuse(http.StatusBadRequest, "invalid_value", path, err.Error())
	}
	return err
}
