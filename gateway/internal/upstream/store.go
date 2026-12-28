package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/store"
)

// Statuses of a server: its last sync's outcome.
const (
	StatusPending     = "pending"
	StatusOK          = "ok"
	StatusUnreachable = "unreachable"
	StatusAuthFailed  = "auth_failed"
	StatusInvalid     = "invalid"
)

// Auth kinds.
const (
	AuthNone   = "none"
	AuthOAuth  = "oauth"
	AuthHeader = "header"
)

var (
	ErrNoSecretsKey = errors.New("storing a server's credential needs CONDUIT_SECRETS_KEY")
	ErrLimit        = errors.New("the workspace has as many MCP servers as it may")
	ErrSlugTaken    = errors.New("the workspace already has a server with this short name")
	ErrSyncing      = errors.New("this server was synced a moment ago")
	// ErrChanged: the tool's definition is not the one the reviewer saw.
	ErrChanged = errors.New("the tool changed since it was read")
)

// Invalid is a refused input, in words for the person who sent it.
type Invalid struct{ msg string }

func (e Invalid) Error() string { return e.msg }

func invalid(format string, args ...any) error { return Invalid{fmt.Sprintf(format, args...)} }

// Server is a connected MCP server as the API shows it. The credential never
// leaves this package.
type Server struct {
	Transport     string     `json:"transport"`
	RunnerOnline  bool       `json:"runner_online"`
	ID            string     `json:"id"`
	Slug          string     `json:"slug"`
	Name          string     `json:"name"`
	URL           string     `json:"url"`
	Host          string     `json:"host"`
	AuthKind      string     `json:"auth_kind"`
	AuthHeader    *string    `json:"auth_header"`
	HasCredential bool       `json:"has_credential"`
	Enabled       bool       `json:"enabled"`
	Status        string     `json:"status"`
	LastError     *string    `json:"last_error"`
	LastSyncedAt  *time.Time `json:"last_synced_at"`
	Tools         int        `json:"tools"`
	NeedReview    int        `json:"tools_need_review"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	// Managed is set while a config file manages the server.
	Managed *store.Managed `json:"managed"`
}

const serverColumns = `u.id::text, u.slug, u.name, COALESCE(u.url, ''), u.auth_kind, u.auth_header, (u.credential_sealed IS NOT NULL OR EXISTS (SELECT 1 FROM upstream_oauth o WHERE o.upstream_id=u.id)), u.enabled,
	u.status, u.last_error, u.last_synced_at, u.created_at, u.updated_at,
	(SELECT count(*) FROM tools t WHERE t.upstream_id = u.id AND t.review_state <> 'removed')::int,
	(SELECT count(*) FROM tools t WHERE t.upstream_id = u.id AND t.review_state IN ('new', 'changed'))::int,
	u.managed_by, u.transport, EXISTS (SELECT 1 FROM runners r JOIN agents a ON a.id=r.agent_id
	 WHERE r.id=u.runner_id AND r.revoked_at IS NULL AND a.revoked_at IS NULL AND r.last_seen > now() - interval '40 seconds'),
	(SELECT array_agg(t.upstream_name) FROM tools t WHERE t.upstream_id = u.id AND t.review_state = 'ok' AND t.risk = 'low')`

func scanServer(row pgx.Row) (Server, error) {
	var s Server
	var marker []byte
	var readOnly []string
	err := row.Scan(&s.ID, &s.Slug, &s.Name, &s.URL, &s.AuthKind, &s.AuthHeader, &s.HasCredential, &s.Enabled,
		&s.Status, &s.LastError, &s.LastSyncedAt, &s.CreatedAt, &s.UpdatedAt, &s.Tools, &s.NeedReview, &marker, &s.Transport, &s.RunnerOnline, &readOnly)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, store.ErrNotFound
	}
	if err == nil {
		s.Managed, err = managedOf(marker, s.spec(readOnly))
	}
	if u, perr := url.Parse(s.URL); perr == nil {
		s.Host = u.Host
	}
	return s, err
}

// Tool is an imported tool as its reviewer sees it.
type Tool struct {
	Name          string          `json:"name"`
	UpstreamName  string          `json:"upstream_name"`
	Title         *string         `json:"title"`
	Description   string          `json:"description"`
	InputSchema   json.RawMessage `json:"input_schema"`
	Risk          string          `json:"risk"`
	EffectiveRisk string          `json:"effective_risk"`
	ReviewState   string          `json:"review_state"`
	// ReadOnlyHint is the server's own claim. It decides nothing.
	ReadOnlyHint bool `json:"read_only_hint"`
	// SpecHash is the newest known definition: Pending's when there is one.
	// A review names it, so nobody accepts a definition they didn't see.
	SpecHash string          `json:"spec_hash"`
	Pending  json.RawMessage `json:"pending"`
}

func (s *Service) List(ctx context.Context, tenant string) ([]Server, error) {
	if tenant == "" {
		return nil, store.ErrNoTenant
	}
	rows, err := s.pool.Query(ctx, `SELECT `+serverColumns+` FROM mcp_upstreams u WHERE u.tenant_id = $1 ORDER BY u.slug`, tenant)
	if err != nil {
		return nil, fmt.Errorf("list servers: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Server, error) { return scanServer(r) })
}

func (s *Service) Get(ctx context.Context, tenant, id string) (Server, []Tool, error) {
	if tenant == "" {
		return Server{}, nil, store.ErrNoTenant
	}
	if !uuidPattern.MatchString(id) {
		return Server{}, nil, store.ErrNotFound
	}
	srv, err := scanServer(s.pool.QueryRow(ctx, `SELECT `+serverColumns+` FROM mcp_upstreams u WHERE u.id = $1::uuid AND u.tenant_id = $2`, id, tenant))
	if err != nil {
		return Server{}, nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT t.name, t.upstream_name, t.title, t.description, t.input_schema, t.risk, `+store.ToolRiskSQL+`, t.review_state,
			t.read_only_hint, `+store.ToolLiveHashSQL+`, t.pending_spec
		FROM tools t WHERE t.upstream_id = $1::uuid AND t.tenant_id = $2 ORDER BY t.name`, id, tenant)
	if err != nil {
		return Server{}, nil, fmt.Errorf("server's tools: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Tool, error) {
		var t Tool
		var pending []byte
		err := r.Scan(&t.Name, &t.UpstreamName, &t.Title, &t.Description, &t.InputSchema, &t.Risk, &t.EffectiveRisk,
			&t.ReviewState, &t.ReadOnlyHint, &t.SpecHash, &pending)
		t.Pending = pending
		return t, err
	})
	return srv, list, err
}

// Auth is a credential as an admin sends it.
type Auth struct {
	Kind   string `json:"kind"`
	Header string `json:"header"`
	Value  string `json:"value"`
}

// Input creates a server.
type Input struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
	URL  string `json:"url"`
	Auth Auth   `json:"auth"`
}

// Patch changes one; nil leaves a field alone.
type Patch struct {
	Name    *string `json:"name"`
	URL     *string `json:"url"`
	Auth    *Auth   `json:"auth"`
	Enabled *bool   `json:"enabled"`
}

var (
	uuidPattern   = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	slugPattern   = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)
	headerPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	// ownHeaders are set by HTTP or by MCP itself.
	ownHeaders = []string{"host", "content-length", "content-type", "content-encoding", "transfer-encoding", "connection",
		"accept", "accept-encoding", "upgrade", "te", "trailer", "traceparent", "last-event-id"}
)

func cleanName(v string) (string, error) {
	v = strings.Join(strings.Fields(cleanText(v)), " ")
	if n := len([]rune(v)); n == 0 || n > 80 {
		return "", invalid("Give the server a name of 1 to 80 characters.")
	}
	return v, nil
}

// checkURL accepts an address the client could reach. The guard still checks
// what it resolves to on every connection.
func (s *Service) checkURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	switch {
	case err != nil || len(raw) > 2048 || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http"):
		return "", invalid("Give the server's full URL, such as https://mcp.example.com/mcp.")
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return "", invalid("The URL can't hold a user, a query or a fragment. Send a key in the auth header instead.")
	case u.Scheme == "http" && !s.guard.AllowAll && len(s.guard.Private) == 0:
		return "", invalid("Use https. Plain http only works for private networks the operator allowed (UPSTREAM_ALLOW_PRIVATE_CIDRS).")
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !s.guard.Allows(ip) {
		return "", invalid("Conduit can't connect to %s: it is a private or reserved address.", u.Hostname())
	}
	return u.String(), nil
}

func checkAuth(a Auth) error {
	switch a.Kind {
	case AuthNone:
		if a.Header != "" || a.Value != "" {
			return invalid("auth.kind is none, so leave out the header and its value.")
		}
		return nil
	case AuthOAuth:
		if a.Header != "" || a.Value != "" {
			return invalid("Connect an OAuth account after adding the server.")
		}
		return nil
	case AuthHeader:
	default:
		return invalid("auth.kind must be none, header or oauth.")
	}
	name := strings.ToLower(a.Header)
	if !headerPattern.MatchString(a.Header) || slices.Contains(ownHeaders, name) || strings.HasPrefix(name, "mcp-") {
		return invalid("%q can't be the auth header. Most servers use Authorization.", clip(a.Header, 64))
	}
	if a.Value == "" || len(a.Value) > 8<<10 || strings.IndexFunc(a.Value, func(r rune) bool { return r < 0x20 || r > 0x7e }) >= 0 {
		return invalid("auth.value must be the header's whole value, in plain ASCII, such as Bearer followed by the key.")
	}
	return nil
}

// sealFor binds a credential to its workspace, its purpose and its row, so a
// ciphertext moved to any other place doesn't open.
func sealFor(tenant, id string) []byte { return []byte(tenant + "|mcp_upstream|" + id) }

func (s *Service) seal(tenant, id string, a Auth) (header *string, sealed []byte, err error) {
	if a.Kind == AuthNone {
		return nil, nil, nil
	}
	if s.box == nil {
		return nil, nil, ErrNoSecretsKey
	}
	sealed, err = s.box.Seal([]byte(a.Value), sealFor(tenant, id))
	return &a.Header, sealed, err
}

// create saves a server, already claimed for the sync that Add does next.
func (s *Service) create(ctx context.Context, tenant string, in Input, by adminlog.Actor) (string, error) {
	if tenant == "" {
		return "", store.ErrNoTenant
	}
	if !slugPattern.MatchString(in.Slug) {
		return "", invalid("The short name starts its tools' names (github in github__create_issue): 1 to 16 lowercase letters and digits, starting with a letter.")
	}
	if in.Name == "" {
		in.Name = in.Slug
	}
	name, err := cleanName(in.Name)
	if err != nil {
		return "", err
	}
	addr, err := s.checkURL(in.URL)
	if err != nil {
		return "", err
	}
	if in.Auth.Kind == "" {
		in.Auth.Kind = AuthNone
	}
	if err := checkAuth(in.Auth); err != nil {
		return "", err
	}
	if in.Auth.Kind == AuthOAuth {
		if s.box == nil || s.oauthRedirect == "" {
			return "", ErrNoSecretsKey
		}
		if _, err := s.oauthURL(addr); err != nil {
			return "", invalid("OAuth requires an HTTPS MCP server URL.")
		}
	}
	var id string
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		id, err = s.insert(ctx, tx, tenant, in.Slug, Spec{Name: name, URL: addr, Auth: SpecAuth{in.Auth.Kind, in.Auth.Header}}, in.Auth.Value, "", by)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("add server: %w", err)
	}
	return id, nil
}

// insert writes a checked server, claimed for its first sync. value is the
// header's value, "" when there is none yet.
func (s *Service) insert(ctx context.Context, tx pgx.Tx, tenant, slug string, spec Spec, value, runnerID string, by adminlog.Actor) (string, error) {
	if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, $1) ON CONFLICT (id) DO NOTHING`, tenant); err != nil {
		return "", err
	}
	// One create at a time per workspace, so the limit is exact.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('conduit:upstreams:' || $1, 0))`, tenant); err != nil {
		return "", err
	}
	var id string
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*), gen_random_uuid()::text FROM mcp_upstreams WHERE tenant_id = $1`, tenant).Scan(&n, &id); err != nil {
		return "", err
	}
	if n >= s.maxServers {
		return "", ErrLimit
	}
	var header *string
	var sealed []byte
	if spec.Auth.Kind == AuthHeader {
		header = &spec.Auth.Header
		if value != "" {
			var err error
			if _, sealed, err = s.seal(tenant, id, Auth{AuthHeader, spec.Auth.Header, value}); err != nil {
				return "", err
			}
		}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO mcp_upstreams (id, tenant_id, slug, name, url, auth_kind, auth_header, credential_sealed, created_by, lease_until, transport, runner_id)
		VALUES ($1::uuid, $2, $3, $4, nullif($5, ''), $6, $7, $8, $9,
			CASE WHEN $11 = '' AND $6 <> 'oauth' THEN now() + make_interval(secs => $10) END,
			CASE WHEN $11 = '' THEN 'http' ELSE 'runner' END, nullif($11, '')::uuid)`,
		id, tenant, slug, spec.Name, spec.URL, spec.Auth.Kind, header, sealed, by.ID, syncLease.Seconds(), runnerID); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return "", ErrSlugTaken
		}
		return "", err
	}
	return id, adminlog.Record(ctx, tx, by.For(tenant, adminlog.UpstreamCreate, adminlog.TargetUpstream, id,
		map[string]any{"slug": slug, "name": spec.Name, "host": hostOf(spec.URL), "auth": spec.Auth.Kind}))
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

func origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

// Update changes a server. Moving it to another origin needs the credential
// again: otherwise an admin who can't read the stored one could have it sent
// to a server of their own.
func (s *Service) Update(ctx context.Context, tenant, id string, p Patch, by adminlog.Actor) error {
	if tenant == "" {
		return store.ErrNoTenant
	}
	if !uuidPattern.MatchString(id) {
		return store.ErrNotFound
	}
	var err error
	if p.Name != nil {
		if *p.Name, err = cleanName(*p.Name); err != nil {
			return err
		}
	}
	if p.URL != nil {
		if *p.URL, err = s.checkURL(*p.URL); err != nil {
			return err
		}
	}
	if p.Auth != nil {
		if err := checkAuth(*p.Auth); err != nil {
			return err
		}
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var name, addr, kind, transport string
		var header *string
		var sealed []byte
		var enabled bool
		err := tx.QueryRow(ctx, `
			SELECT name, COALESCE(url, ''), auth_kind, auth_header, credential_sealed, enabled, transport FROM mcp_upstreams
			WHERE id = $1::uuid AND tenant_id = $2 FOR UPDATE`, id, tenant).Scan(&name, &addr, &kind, &header, &sealed, &enabled, &transport)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if transport == "runner" && (p.URL != nil || p.Auth != nil) {
			return invalid("A local server's connection is managed on its machine.")
		}
		if (kind == AuthOAuth && (p.URL != nil || p.Auth != nil)) || (p.Auth != nil && p.Auth.Kind == AuthOAuth) {
			return invalid("The OAuth connection is fixed. Reconnect the account or add a different server.")
		}
		changed := []string{}
		if p.Name != nil && *p.Name != name {
			name, changed = *p.Name, append(changed, "name")
		}
		if p.URL != nil && *p.URL != addr {
			if kind == AuthHeader && p.Auth == nil && origin(*p.URL) != origin(addr) {
				return invalid("The new URL is another server, so send its credential too: Conduit won't send the stored one there.")
			}
			addr, changed = *p.URL, append(changed, "url")
		}
		if p.Auth != nil {
			if header, sealed, err = s.seal(tenant, id, *p.Auth); err != nil {
				return err
			}
			kind, changed = p.Auth.Kind, append(changed, "credential")
		}
		if p.Enabled != nil && *p.Enabled != enabled {
			enabled, changed = *p.Enabled, append(changed, "enabled")
		}
		if len(changed) == 0 {
			return nil
		}
		if _, err := tx.Exec(ctx, `
			UPDATE mcp_upstreams SET name = $3, url = nullif($4, ''), auth_kind = $5, auth_header = $6, credential_sealed = $7, enabled = $8,
				updated_at = clock_timestamp(), next_sync_at = now(), lease_until = NULL
			WHERE id = $1::uuid AND tenant_id = $2`, id, tenant, name, addr, kind, header, sealed, enabled); err != nil {
			return err
		}
		return adminlog.Record(ctx, tx, by.For(tenant, adminlog.UpstreamUpdate, adminlog.TargetUpstream, id,
			map[string]any{"name": name, "changed": changed, "host": hostOf(addr), "enabled": enabled}))
	})
	if err != nil {
		return fmt.Errorf("change server: %w", err)
	}
	s.changed(tenant)
	return nil
}

// Delete removes a server with its tools, their grants and their approval
// policies, so a later server with the same short name starts with nothing.
func (s *Service) Delete(ctx context.Context, tenant, id string, by adminlog.Actor) error {
	if tenant == "" {
		return store.ErrNoTenant
	}
	if !uuidPattern.MatchString(id) {
		return store.ErrNotFound
	}
	var gone Removed
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) (err error) {
		gone, err = s.DeleteTx(ctx, tx, tenant, id, by)
		return err
	})
	if err != nil {
		return fmt.Errorf("remove server: %w", err)
	}
	s.AfterDelete(ctx, tenant, gone)
	return nil
}

// Removed is what a deleted server leaves to clean up once it is committed.
type Removed struct {
	ID, Slug    string
	Tools       []string
	oauthSealed []byte
}

// DeleteTx deletes a server inside tx. Call AfterDelete once it commits.
func (s *Service) DeleteTx(ctx context.Context, tx pgx.Tx, tenant, id string, by adminlog.Actor) (Removed, error) {
	gone := Removed{ID: id}
	err := tx.QueryRow(ctx, `SELECT slug FROM mcp_upstreams WHERE id = $1::uuid AND tenant_id = $2 FOR UPDATE`, id, tenant).Scan(&gone.Slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return gone, store.ErrNotFound
	}
	if err != nil {
		return gone, err
	}
	err = tx.QueryRow(ctx, `SELECT sealed FROM upstream_oauth WHERE upstream_id=$1::uuid`, id).Scan(&gone.oauthSealed)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return gone, err
	}
	// Tools first: deleting them waits for grants being made (FOR KEY
	// SHARE), and the grants are then all here to delete.
	rows, err := tx.Query(ctx, `DELETE FROM tools WHERE upstream_id = $1::uuid AND tenant_id = $2 RETURNING name`, id, tenant)
	if err != nil {
		return gone, err
	}
	if gone.Tools, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return gone, err
	}
	grants, err := tx.Exec(ctx, `DELETE FROM grants WHERE tenant_id = $1 AND tool_name = ANY($2)`, tenant, gone.Tools)
	if err != nil {
		return gone, err
	}
	policies, err := tx.Exec(ctx, `DELETE FROM approval_policies WHERE tenant_id = $1 AND tool_name = ANY($2)`, tenant, gone.Tools)
	if err != nil {
		return gone, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM mcp_upstreams WHERE id = $1::uuid`, id); err != nil {
		return gone, err
	}
	return gone, adminlog.Record(ctx, tx, by.For(tenant, adminlog.UpstreamDelete, adminlog.TargetUpstream, id,
		map[string]any{"slug": gone.Slug, "tools": len(gone.Tools), "grants": grants.RowsAffected(), "policies": policies.RowsAffected()}))
}

// AfterDelete drops what this gateway holds for a removed server and ends the
// calls that were waiting on its tools.
func (s *Service) AfterDelete(ctx context.Context, tenant string, gone Removed) {
	s.client.Forget(gone.ID)
	s.changed(tenant)
	s.revokeOAuth(ctx, tenant, gone.ID, gone.oauthSealed)
	if s.CloseCalls != nil && len(gone.Tools) > 0 {
		if err := s.CloseCalls(context.WithoutCancel(ctx), tenant, gone.Tools, "the MCP server "+gone.Slug+" was removed"); err != nil {
			// They can't run, and still expire on their own.
			s.log.ErrorContext(ctx, "close the held calls of a removed server", "error", err, "tenant", tenant)
		}
	}
}

// Review is one tool's: the definition the person saw, and its risk.
type Review struct {
	Name     string `json:"name"`
	SpecHash string `json:"spec_hash"`
	Risk     string `json:"risk"`
}

// Review accepts the current definitions of a server's tools and sets their
// risk, all or none.
func (s *Service) Review(ctx context.Context, tenant, id string, reviews []Review, by adminlog.Actor) error {
	if tenant == "" {
		return store.ErrNoTenant
	}
	if !uuidPattern.MatchString(id) {
		return store.ErrNotFound
	}
	if len(reviews) == 0 || len(reviews) > maxTools {
		return invalid("Send 1 to %d tools.", maxTools)
	}
	seen := map[string]bool{}
	for _, r := range reviews {
		if r.Risk != "low" && r.Risk != "high" {
			return invalid("risk must be low (runs without asking) or high (waits for approval).")
		}
		if seen[r.Name] {
			return invalid("%s is listed twice.", clip(r.Name, 64))
		}
		seen[r.Name] = true
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return s.ReviewTx(ctx, tx, tenant, id, reviews, by)
	})
	if err != nil {
		return fmt.Errorf("review tools: %w", err)
	}
	s.changed(tenant)
	return nil
}

// ReviewTx is Review inside tx, for reviews that are already checked.
func (s *Service) ReviewTx(ctx context.Context, tx pgx.Tx, tenant, id string, reviews []Review, by adminlog.Actor) error {
	// Rows are locked in one order, whatever order they were sent in.
	reviews = slices.Clone(reviews)
	slices.SortFunc(reviews, func(a, b Review) int { return strings.Compare(a.Name, b.Name) })
	byRisk := map[string][]string{}
	for _, r := range reviews {
		byRisk[r.Risk] = append(byRisk[r.Risk], r.Name)
		var hash, state string
		err := tx.QueryRow(ctx, `
			SELECT `+store.ToolLiveHashSQL+`, t.review_state FROM tools t
			WHERE t.tenant_id = $1 AND t.upstream_id = $2::uuid AND t.name = $3 FOR UPDATE`, tenant, id, r.Name).Scan(&hash, &state)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if hash != r.SpecHash || state == store.ReviewRemoved {
			return fmt.Errorf("%s: %w", r.Name, ErrChanged)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE tools SET risk = $3, review_state = 'ok', updated_at = now(), pending_spec = NULL,
				spec_hash = COALESCE(pending_spec ->> 'spec_hash', spec_hash),
				title = CASE WHEN pending_spec IS NULL THEN title ELSE pending_spec ->> 'title' END,
				description = COALESCE(pending_spec ->> 'description', description),
				input_schema = COALESCE(pending_spec -> 'input_schema', input_schema),
				read_only_hint = COALESCE((pending_spec ->> 'read_only_hint')::boolean, read_only_hint)
			WHERE tenant_id = $1 AND name = $2`, tenant, r.Name, r.Risk); err != nil {
			return err
		}
	}
	detail := map[string]any{"count": len(reviews)}
	for risk, names := range byRisk {
		if len(names) > 50 { // an event's detail is at most 8 KiB
			names = append(slices.Clone(names[:50]), "...")
		}
		detail[risk] = names
	}
	return adminlog.Record(ctx, tx, by.For(tenant, adminlog.ToolReview, adminlog.TargetUpstream, id, detail))
}
