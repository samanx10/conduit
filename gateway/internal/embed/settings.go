package embed

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
)

// Admin events for embedding changes (contract K2 format <noun>.<verb>),
// listed with every other action in adminlog.
const (
	ActionSpaceSet      = adminlog.EmbeddingSpaceSet
	ActionReembedCancel = adminlog.EmbeddingReembedCancel
	ActionKeySet        = adminlog.EmbeddingKeySet
	ActionKeyClear      = adminlog.EmbeddingKeyClear
	TargetEmbedding     = adminlog.TargetEmbedding
)

// Settings is a workspace's embeddings: which space it searches, a switch to
// another one (a re-embed in the background), and its BYOK provider.
//
// Switching never interrupts search. It sets tenants.embedding_space_next and
// queues one reembed_jobs row per ready document, in one transaction that
// holds the tenant row; the worker writes the new space and new uploads go
// to both, and the last job to finish flips the tenant
// (ingest/ingest/reembed.py). Until then every search reads the old space.
type Settings struct {
	pool *pgxpool.Pool
	res  *DBResolver
	keys *Keys
	// LocalConfigured is whether this gateway has EMBEDDER_URL.
	LocalConfigured bool
	// AllowBYOK is ALLOW_BYOK_EMBEDDINGS.
	AllowBYOK bool
}

func NewSettings(pool *pgxpool.Pool, res *DBResolver, keys *Keys, localConfigured, allowBYOK bool) *Settings {
	return &Settings{pool: pool, res: res, keys: keys, LocalConfigured: localConfigured, AllowBYOK: allowBYOK}
}

// SpaceInfo is a space as the settings page shows it.
type SpaceInfo struct {
	ID       int16  `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	// External is true when document text leaves this deployment to embed.
	External bool `json:"external"`
	// Available is whether this workspace can switch to it now; Reason says
	// why not.
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	// The answer gate measured for this space, and how.
	MinScore    float64 `json:"min_score"`
	MinCoverage float64 `json:"min_coverage"`
}

// Progress is the re-embed toward Next.
type Progress struct {
	Total     int     `json:"total"`
	Done      int     `json:"done"`
	Running   int     `json:"running"`
	Queued    int     `json:"queued"`
	Failed    int     `json:"failed"`
	LastError *string `json:"last_error"`
}

type Status struct {
	Active  SpaceInfo   `json:"active"`
	Next    *SpaceInfo  `json:"next"`
	Reembed *Progress   `json:"reembed"`
	Spaces  []SpaceInfo `json:"spaces"`
	Key     KeyInfo     `json:"key"`
	// KeysEnabled is false when the gateway can't seal keys (no
	// CONDUIT_SECRETS_KEY); BYOKAllowed is the operator's switch.
	KeysEnabled     bool `json:"keys_enabled"`
	BYOKAllowed     bool `json:"byok_allowed"`
	LocalConfigured bool `json:"local_configured"`
	// DegradedSearches counts keyword-only searches on this gateway since it
	// started (all workspaces): a sign the embedder is or was down.
	DegradedSearches uint64 `json:"degraded_searches"`
}

func (s *Settings) info(sp Space) SpaceInfo {
	in := SpaceInfo{ID: sp.ID, Name: sp.Name, Provider: sp.Provider, Model: sp.Model,
		External: sp.Provider == ProviderOpenAI || sp.Provider == ProviderGemini,
		MinScore: sp.MinEvidenceScore, MinCoverage: sp.MinCoverage, Available: true}
	switch sp.Provider {
	case ProviderLocal:
		if !s.LocalConfigured {
			in.Available, in.Reason = false, "This deployment runs no local embedder (EMBEDDER_URL)."
		}
	case ProviderOpenAI, ProviderGemini:
		switch {
		case !s.AllowBYOK:
			in.Available, in.Reason = false, "Your operator has turned off workspace embedding providers."
		case !s.keys.Enabled():
			in.Available, in.Reason = false, "This deployment can't store keys (no CONDUIT_SECRETS_KEY)."
		}
	}
	return in
}

// Get returns the workspace's embeddings status.
func (s *Settings) Get(ctx context.Context, tenant string) (Status, error) {
	return s.status(ctx, s.pool, tenant)
}

func (s *Settings) status(ctx context.Context, q Querier, tenant string) (Status, error) {
	spaces, err := s.res.Spaces(ctx)
	if err != nil {
		return Status{}, err
	}
	ts, err := TenantSpaceIDs(ctx, q, tenant)
	if err != nil {
		return Status{}, err
	}
	st := Status{KeysEnabled: s.keys.Enabled(), BYOKAllowed: s.AllowBYOK, LocalConfigured: s.LocalConfigured,
		DegradedSearches: s.res.Degraded()}
	ids := make([]int, 0, len(spaces))
	for id := range spaces {
		ids = append(ids, int(id))
	}
	sort.Ints(ids)
	for _, id := range ids {
		sp := spaces[int16(id)]
		if id > int(SpaceGemini) {
			continue // test or operator-only spaces are not offered
		}
		st.Spaces = append(st.Spaces, s.info(sp))
	}
	st.Active = s.info(spaces[ts.Active])
	if ts.Next != nil {
		next := s.info(spaces[*ts.Next])
		st.Next = &next
		p, err := progress(ctx, q, tenant, *ts.Next)
		if err != nil {
			return Status{}, err
		}
		st.Reembed = &p
	}
	if s.keys.Enabled() {
		if st.Key, err = s.keys.Get(ctx, q, tenant); err != nil {
			return Status{}, err
		}
	}
	return st, nil
}

func progress(ctx context.Context, q Querier, tenant string, target int16) (Progress, error) {
	var p Progress
	err := q.QueryRow(ctx, `
		SELECT count(*)::int,
		       count(*) FILTER (WHERE status = 'done')::int,
		       count(*) FILTER (WHERE status = 'running')::int,
		       count(*) FILTER (WHERE status = 'queued')::int,
		       count(*) FILTER (WHERE status = 'failed')::int,
		       (SELECT last_error FROM reembed_jobs
		        WHERE tenant_id = $1 AND target_space = $2 AND last_error IS NOT NULL
		        ORDER BY updated_at DESC LIMIT 1)
		FROM reembed_jobs WHERE tenant_id = $1 AND target_space = $2`, tenant, target,
	).Scan(&p.Total, &p.Done, &p.Running, &p.Queued, &p.Failed, &p.LastError)
	if err != nil {
		return Progress{}, fmt.Errorf("re-embed progress: %w", err)
	}
	return p, nil
}

// Change is a PUT /v1/settings/embeddings body.
type Change struct {
	// Space is the name of the space to search ("leaf-ir-768").
	Space string `json:"space"`
	// Key is stored first when given (a BYOK space needs one).
	Key *KeyInput `json:"key,omitempty"`
	// ConfirmExternal must be true to move to a space whose provider is
	// outside this deployment: document text will be sent to it.
	ConfirmExternal bool `json:"confirm_external"`
}

// Put applies a change. Choosing the active space while a re-embed runs
// cancels it; choosing the space being re-embedded again retries its failed
// documents; choosing another starts a re-embed (cancelling any other).
func (s *Settings) Put(ctx context.Context, tenant string, by adminlog.Actor, c Change) (Status, error) {
	spaces, err := s.res.Spaces(ctx)
	if err != nil {
		return Status{}, err
	}
	var target *Space
	for _, sp := range spaces {
		if sp.Name == c.Space && sp.ID <= SpaceGemini {
			target = &sp
			break
		}
	}
	if target == nil {
		return Status{}, ErrInvalid{fmt.Sprintf("unknown embedding space %q", c.Space)}
	}
	info := s.info(*target)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Status{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, $1) ON CONFLICT (id) DO NOTHING`, tenant); err != nil {
		return Status{}, err
	}
	// The tenant row lock serialises switches with each other and with the
	// worker's flip and its choice of spaces to write (FOR SHARE there).
	if _, err := tx.Exec(ctx, `SELECT 1 FROM tenants WHERE id = $1 FOR UPDATE`, tenant); err != nil {
		return Status{}, err
	}
	ts, err := TenantSpaceIDs(ctx, tx, tenant)
	if err != nil {
		return Status{}, err
	}

	if c.Key != nil {
		if !s.AllowBYOK {
			return Status{}, ErrInvalid{"Your operator has turned off workspace embedding providers."}
		}
		cur, err := s.keys.Get(ctx, tx, tenant)
		if err != nil {
			return Status{}, err
		}
		if inUse(ts, cur.Provider) && cur.Configured {
			norm, err := s.keys.normalise(*c.Key)
			if err != nil {
				return Status{}, err
			}
			base := ""
			if norm.Provider == ProviderOpenAI {
				base = norm.BaseURL
			}
			if norm.Provider != cur.Provider || norm.Model != cur.Model || base != deref(cur.BaseURL) || *norm.SendDimensions != cur.SendDimensions {
				return Status{}, ErrInvalid{"That provider is in use, so only its key can change here. To use another model, switch to the local space first, then back."}
			}
		}
		saved, err := s.keys.put(ctx, tx, tenant, by.ID, *c.Key)
		if err != nil {
			return Status{}, err
		}
		detail := map[string]any{"provider": saved.Provider, "model": saved.Model, "key_last4": saved.Last4}
		if saved.BaseURL != nil {
			detail["base_url"] = *saved.BaseURL
		}
		if err := adminlog.Record(ctx, tx, by.For(tenant, ActionKeySet, TargetEmbedding, tenant, detail)); err != nil {
			return Status{}, err
		}
	}

	switch {
	case target.ID == ts.Active && ts.Next == nil:
		// Nothing to switch (perhaps only a key rotation).
	case target.ID == ts.Active:
		if err := cancel(ctx, tx, tenant, *ts.Next); err != nil {
			return Status{}, err
		}
		if err := adminlog.Record(ctx, tx, by.For(tenant, ActionReembedCancel, TargetEmbedding, tenant,
			map[string]any{"space": spaces[*ts.Next].Name})); err != nil {
			return Status{}, err
		}
	case ts.Next != nil && target.ID == *ts.Next:
		// Already moving there: retry what failed.
		if _, err := tx.Exec(ctx, `
			UPDATE reembed_jobs SET status = 'queued', attempts = 0, retries = 0, not_before = NULL,
			       last_error = NULL, updated_at = now()
			WHERE tenant_id = $1 AND target_space = $2 AND status = 'failed'`, tenant, target.ID); err != nil {
			return Status{}, err
		}
	default:
		if !info.Available {
			return Status{}, ErrInvalid{info.Reason}
		}
		if info.External && !c.ConfirmExternal {
			return Status{}, ErrInvalid{"Confirm that your documents' text may be sent to " + target.Provider + " (confirm_external)."}
		}
		if info.External {
			key, err := s.keys.Get(ctx, tx, tenant)
			if err != nil {
				return Status{}, err
			}
			if !key.Configured || key.Provider != target.Provider {
				return Status{}, ErrInvalid{"Add a " + target.Provider + " key for this workspace first."}
			}
		}
		if ts.Next != nil {
			if err := cancel(ctx, tx, tenant, *ts.Next); err != nil {
				return Status{}, err
			}
		}
		n, err := start(ctx, tx, tenant, ts.Active, target.ID)
		if err != nil {
			return Status{}, err
		}
		if err := adminlog.Record(ctx, tx, by.For(tenant, ActionSpaceSet, TargetEmbedding, tenant, map[string]any{
			"from": spaces[ts.Active].Name, "to": target.Name, "documents": n})); err != nil {
			return Status{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Status{}, err
	}
	return s.Get(ctx, tenant)
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func inUse(ts TenantSpaces, provider string) bool {
	id, ok := ProviderSpace(provider)
	return ok && (ts.Active == id || (ts.Next != nil && *ts.Next == id))
}

// start queues the re-embed into target, or flips at once when the tenant has
// no ready document (pending ones are written to the active space by the
// worker, which reads it when it writes).
func start(ctx context.Context, tx pgx.Tx, tenant string, active, target int16) (int, error) {
	tag, err := tx.Exec(ctx, `
		INSERT INTO reembed_jobs (tenant_id, document_id, target_space)
		SELECT tenant_id, id, $2 FROM documents WHERE tenant_id = $1 AND status = 'ready'
		ON CONFLICT (document_id, target_space) WHERE status IN ('queued', 'running') DO NOTHING`, tenant, target)
	if err != nil {
		return 0, fmt.Errorf("queue re-embed: %w", err)
	}
	n := int(tag.RowsAffected())
	if n == 0 {
		if _, err := tx.Exec(ctx, `UPDATE tenants SET embedding_space = $2, embedding_space_next = NULL WHERE id = $1`, tenant, target); err != nil {
			return 0, err
		}
		// Vectors of documents that never became ready (failed ones) are
		// of no use in a space nobody searches.
		_, err = tx.Exec(ctx, `DELETE FROM chunk_embeddings WHERE tenant_id = $1 AND space = $2`, tenant, active)
		return 0, err
	}
	// Pin the active space explicitly: if the instance default changes while
	// this runs, the tenant keeps searching what it has vectors for.
	_, err = tx.Exec(ctx, `UPDATE tenants SET embedding_space = $2, embedding_space_next = $3 WHERE id = $1`, tenant, active, target)
	return n, err
}

// cancel stops a re-embed: its jobs and the vectors already written for it
// go. A job running right now loses its row, so its fenced write fails and
// writes nothing.
func cancel(ctx context.Context, tx pgx.Tx, tenant string, next int16) error {
	if _, err := tx.Exec(ctx, `DELETE FROM reembed_jobs WHERE tenant_id = $1 AND target_space = $2`, tenant, next); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM chunk_embeddings WHERE tenant_id = $1 AND space = $2`, tenant, next); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE tenants SET embedding_space_next = NULL WHERE id = $1`, tenant)
	return err
}

// ErrKeyInUse refuses to delete the key of the provider a workspace searches
// with (or is moving to).
var ErrKeyInUse = errors.New("the workspace searches with this provider: switch to another space before removing its key")

// DeleteKey removes the workspace's BYOK key.
func (s *Settings) DeleteKey(ctx context.Context, tenant string, by adminlog.Actor) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(ctx, `SELECT 1 FROM tenants WHERE id = $1 FOR UPDATE`, tenant); err != nil {
		return err
	}
	ts, err := TenantSpaceIDs(ctx, tx, tenant)
	if err != nil {
		return err
	}
	var provider string
	err = tx.QueryRow(ctx, `SELECT provider FROM tenant_embedding_keys WHERE tenant_id = $1`, tenant).Scan(&provider)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if inUse(ts, provider) {
		return ErrKeyInUse
	}
	if _, err := tx.Exec(ctx, `DELETE FROM tenant_embedding_keys WHERE tenant_id = $1`, tenant); err != nil {
		return err
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, ActionKeyClear, TargetEmbedding, tenant, map[string]any{"provider": provider})); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
