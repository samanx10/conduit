package upstream

// What config as code (internal/manifest) reads and writes of a server. A
// file says how to reach it and which tools only read. It never holds the
// credential, which an admin gives the server separately.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/store"
)

// Spec is what a file says about a server. ReadOnly names, by the server's own
// names, the tools that run without asking; nil leaves every tool's risk alone.
type Spec struct {
	Name     string    `json:"name"`
	URL      string    `json:"url"`
	Auth     SpecAuth  `json:"auth"`
	ReadOnly *[]string `json:"read_only,omitempty"`
}

// SpecAuth is how Conduit authenticates, without the secret.
type SpecAuth struct {
	Kind   string `json:"kind"`
	Header string `json:"header,omitempty"`
}

// String is the auth as a plan shows it.
func (a SpecAuth) String() string {
	if a.Kind == AuthHeader {
		return "header " + a.Header
	}
	return AuthNone
}

// Diff names the fields of s that differ from applied.
func (s Spec) Diff(applied Spec) []string {
	out := []string{}
	if s.Name != applied.Name {
		out = append(out, "name")
	}
	if s.URL != applied.URL {
		out = append(out, "url")
	}
	if s.Auth != applied.Auth {
		out = append(out, "auth")
	}
	if applied.ReadOnly != nil && s.ReadOnly != nil && !slices.Equal(*s.ReadOnly, *applied.ReadOnly) {
		out = append(out, "read_only")
	}
	return out
}

func (s Server) spec(readOnly []string) Spec {
	auth := SpecAuth{Kind: s.AuthKind}
	if s.AuthHeader != nil {
		auth.Header = *s.AuthHeader
	}
	ro := append([]string{}, readOnly...)
	slices.Sort(ro)
	return Spec{Name: s.Name, URL: s.URL, Auth: auth, ReadOnly: &ro}
}

func managedOf(marker []byte, now Spec) (*store.Managed, error) {
	m, err := store.ParseMarker(marker)
	if err != nil || m == nil {
		return nil, err
	}
	var applied Spec
	if err := json.Unmarshal(m.Spec, &applied); err != nil {
		return m.View([]string{"name", "url", "auth", "read_only"}), nil
	}
	return m.View(now.Diff(applied)), nil
}

// CheckSpec is the dashboard's own checks on what a file says about a server.
// It returns the spec as it would be stored.
func (s *Service) CheckSpec(slug string, in Spec) (Spec, error) {
	if !slugPattern.MatchString(slug) {
		return in, invalid("A server's key is its tools' prefix: 1 to 16 lowercase letters and digits, starting with a letter.")
	}
	if in.Name == "" {
		in.Name = slug
	}
	var err error
	if in.Name, err = cleanName(in.Name); err != nil {
		return in, err
	}
	if in.URL, err = s.checkURL(in.URL); err != nil {
		return in, err
	}
	switch in.Auth.Kind {
	case "":
		in.Auth.Kind = AuthNone
		fallthrough
	case AuthNone:
		if in.Auth.Header != "" {
			return in, invalid("auth.kind is none, so leave out the header.")
		}
	case AuthHeader:
		// The value is checked when it is given; any will do for the name.
		return in, checkAuth(Auth{AuthHeader, in.Auth.Header, "x"})
	default:
		return in, invalid("auth.kind must be none or header.")
	}
	return in, nil
}

// Max is how many servers a workspace may connect.
func (s *Service) Max() int { return s.maxServers }

// Current is a server as a plan starts from it.
type Current struct {
	ID, Slug      string
	Spec          Spec
	HasCredential bool
	Marker        *store.Marker
	Managed       *store.Managed
	Tools         []CurrentTool
}

// CurrentTool is one imported tool that the server still offers.
type CurrentTool struct {
	Name, UpstreamName, Risk, State, Hash string
}

// MovesCredential reports whether spec would send the stored credential
// somewhere it was not given for.
func (c Current) MovesCredential(spec Spec) bool {
	return c.HasCredential && (spec.Auth.Kind != AuthHeader || origin(spec.URL) != origin(c.Spec.URL))
}

// CurrentIn reads a workspace's servers through q, in slug order.
func (s *Service) CurrentIn(ctx context.Context, q store.Querier, tenant string) ([]Current, error) {
	if tenant == "" {
		return nil, store.ErrNoTenant
	}
	rows, err := q.Query(ctx, `SELECT `+serverColumns+` FROM mcp_upstreams u WHERE u.tenant_id = $1 AND u.transport = 'http' AND u.auth_kind <> 'oauth' ORDER BY u.slug`, tenant)
	if err != nil {
		return nil, fmt.Errorf("list servers: %w", err)
	}
	markers := map[string]*store.Marker{}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Server, error) { return scanServer(r) })
	if err != nil {
		return nil, err
	}
	rows, err = q.Query(ctx, `SELECT id::text, managed_by FROM mcp_upstreams WHERE tenant_id = $1 AND managed_by IS NOT NULL`, tenant)
	if err != nil {
		return nil, fmt.Errorf("server markers: %w", err)
	}
	var id string
	var raw []byte
	if _, err := pgx.ForEachRow(rows, []any{&id, &raw}, func() (err error) {
		markers[id], err = store.ParseMarker(raw)
		return err
	}); err != nil {
		return nil, fmt.Errorf("server markers: %w", err)
	}
	tools := map[string][]CurrentTool{}
	rows, err = q.Query(ctx, `
		SELECT t.upstream_id::text, t.name, t.upstream_name, t.risk, t.review_state, `+store.ToolLiveHashSQL+`
		FROM tools t WHERE t.tenant_id = $1 AND t.kind = 'mcp' AND t.review_state <> 'removed' ORDER BY t.name`, tenant)
	if err != nil {
		return nil, fmt.Errorf("server tools: %w", err)
	}
	var t CurrentTool
	if _, err := pgx.ForEachRow(rows, []any{&id, &t.Name, &t.UpstreamName, &t.Risk, &t.State, &t.Hash}, func() error {
		tools[id] = append(tools[id], t)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("server tools: %w", err)
	}
	out := make([]Current, 0, len(list))
	for _, srv := range list {
		ro := []string{}
		for _, t := range tools[srv.ID] {
			if t.State == store.ReviewOK && t.Risk == "low" {
				ro = append(ro, t.UpstreamName)
			}
		}
		out = append(out, Current{ID: srv.ID, Slug: srv.Slug, Spec: srv.spec(ro), HasCredential: srv.HasCredential,
			Marker: markers[srv.ID], Managed: srv.Managed, Tools: tools[srv.ID]})
	}
	return out, nil
}

// LockTx locks the servers a plan changes, with their tools.
func (s *Service) LockTx(ctx context.Context, tx pgx.Tx, tenant string, ids []string) error {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM mcp_upstreams WHERE tenant_id = $1 AND id = ANY($2::uuid[]) ORDER BY id FOR UPDATE`, tenant, ids); err != nil {
		return fmt.Errorf("lock servers: %w", err)
	}
	_, err := tx.Exec(ctx, `SELECT 1 FROM tools WHERE tenant_id = $1 AND upstream_id = ANY($2::uuid[]) ORDER BY name FOR UPDATE`, tenant, ids)
	if err != nil {
		return fmt.Errorf("lock server tools: %w", err)
	}
	return nil
}

// CreateTx connects a server a file declares. It has no credential yet.
func (s *Service) CreateTx(ctx context.Context, tx pgx.Tx, tenant, slug string, spec Spec, by adminlog.Actor) (string, error) {
	id, err := s.insert(ctx, tx, tenant, slug, spec, "", "", by)
	if err != nil {
		return "", err
	}
	// Claimed by insert for a sync that the caller only makes after commit.
	_, err = tx.Exec(ctx, `UPDATE mcp_upstreams SET lease_until = NULL WHERE id = $1::uuid AND tenant_id = $2`, id, tenant)
	return id, err
}

// UpdateTx changes a server's name, URL and auth to spec. A stored credential
// is dropped rather than sent somewhere it was not given for.
func (s *Service) UpdateTx(ctx context.Context, tx pgx.Tx, tenant string, cur Current, spec Spec, changed []string, by adminlog.Actor) error {
	var header *string
	if spec.Auth.Kind == AuthHeader {
		header = &spec.Auth.Header
	}
	drop := cur.MovesCredential(spec)
	// updated_at moves only for the connection, so a sync in flight survives a rename.
	tag, err := tx.Exec(ctx, `
		UPDATE mcp_upstreams SET name = $3, url = $4, auth_kind = $5, auth_header = $6,
			credential_sealed = CASE WHEN $7 THEN NULL ELSE credential_sealed END,
			updated_at = CASE WHEN url = $4 AND auth_kind = $5 AND auth_header IS NOT DISTINCT FROM $6 THEN updated_at ELSE clock_timestamp() END,
			next_sync_at = now()
		WHERE id = $1::uuid AND tenant_id = $2`, cur.ID, tenant, spec.Name, spec.URL, spec.Auth.Kind, header, drop)
	if err != nil {
		return fmt.Errorf("change server: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return store.ErrNotFound
	}
	if drop {
		changed = append(slices.Clone(changed), "credential")
	}
	u, _ := url.Parse(spec.URL)
	return adminlog.Record(ctx, tx, by.For(tenant, adminlog.UpstreamUpdate, adminlog.TargetUpstream, cur.ID,
		map[string]any{"name": spec.Name, "changed": changed, "host": u.Host}))
}

// MarkTx records that a file manages the server, as spec.
func (s *Service) MarkTx(ctx context.Context, tx pgx.Tx, tenant, id string, m store.Marker) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE mcp_upstreams SET managed_by = $3 WHERE id = $1::uuid AND tenant_id = $2`, id, tenant, raw)
	return err
}

// Unmanage hands a server back to the dashboard.
func (s *Service) Unmanage(ctx context.Context, tenant, id string, by adminlog.Actor) error {
	if tenant == "" {
		return store.ErrNoTenant
	}
	if !uuidPattern.MatchString(id) {
		return store.ErrNotFound
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var slug string
		var managed bool
		err := tx.QueryRow(ctx, `SELECT slug, managed_by IS NOT NULL FROM mcp_upstreams WHERE id = $1::uuid AND tenant_id = $2 FOR UPDATE`,
			id, tenant).Scan(&slug, &managed)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return store.ErrNotFound
		case err != nil:
			return err
		case !managed:
			return store.ErrNotManaged
		}
		if _, err := tx.Exec(ctx, `UPDATE mcp_upstreams SET managed_by = NULL WHERE id = $1::uuid AND tenant_id = $2`, id, tenant); err != nil {
			return err
		}
		return adminlog.Record(ctx, tx, by.For(tenant, adminlog.UpstreamUpdate, adminlog.TargetUpstream, id,
			map[string]any{"slug": slug, "changed": []string{"managed"}}))
	})
}
