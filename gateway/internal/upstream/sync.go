package upstream

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/netguard"
	"github.com/samanx10/conduit/gateway/internal/obs"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/runner"
	"github.com/samanx10/conduit/gateway/internal/secrets"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

const (
	maxTools       = 200
	maxPages       = 20
	maxSchema      = 64 << 10
	maxDescription = 8 << 10
	// maxToolName leaves room for what clients put in front of a name:
	// mcp__conduit__ is 14, and some model APIs stop at 64 (contract K-1).
	maxToolName = 50
	listTimeout = 20 * time.Second
	// syncLease keeps other gateways off a server while one syncs it.
	syncLease = time.Minute
	// syncPause is the least time between two syncs a person asks for.
	syncPause = 10 * time.Second
	syncBatch = 10
)

// Service is a workspace's MCP servers: their rows, their syncs and, through
// Bind, their tools.
type Service struct {
	oauthGuard    netguard.Policy
	oauthHTTP     *http.Client
	oauthRedirect string
	OAuthFailed   func(context.Context, pgx.Tx, string, string, string) error
	RunnerQueue   *runner.Queue
	pool          *pgxpool.Pool
	box           *secrets.Box
	guard         netguard.Policy
	client        *Client
	interval      time.Duration
	maxServers    int
	log           *slog.Logger

	// Changed drops what this gateway caches about a workspace's tools and
	// policies. CloseCalls ends the held calls of tools that are gone.
	Changed    func(tenant string)
	CloseCalls func(ctx context.Context, tenant string, tools []string, why string) error
}

// Options configure New.
type Options struct {
	WebURL      string
	Guard       netguard.Policy
	Version     string
	CallTimeout time.Duration
	Interval    time.Duration
	MaxServers  int
}

// New wires the service. A nil box refuses servers with a credential.
func New(pool *pgxpool.Pool, box *secrets.Box, o Options, log *slog.Logger) *Service {
	redirect := ""
	if o.WebURL != "" {
		redirect = strings.TrimRight(o.WebURL, "/") + "/oauth/upstream/callback"
	}
	oauthGuard := o.Guard
	if o.Guard.AllowAll {
		oauthGuard.AllowAll = false
		oauthGuard.Private = append(slices.Clone(oauthGuard.Private),
			netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128"))
	}
	return &Service{oauthGuard: oauthGuard, oauthHTTP: oauthGuard.Client(4, oauthTimeout), oauthRedirect: redirect, pool: pool, box: box, guard: o.Guard, client: NewClient(o.Guard, o.Version, o.CallTimeout, log),
		interval: o.Interval, maxServers: o.MaxServers, log: log}
}

func (s *Service) changed(tenant string) {
	if s.Changed != nil {
		s.Changed(tenant)
	}
}

// Bind gives an imported tool its implementation (tools.Binder).
func (s *Service) Bind(t store.Tool) tools.Func {
	if t.Kind != store.ToolMCP || t.UpstreamID == "" {
		return nil
	}
	return func(ctx context.Context, scope retrieval.Scope, args json.RawMessage) (any, error) {
		started := time.Now()
		out, err := s.call(ctx, scope.Tenant, t, args)
		obs.UpstreamSeconds.Observe(time.Since(started).Seconds())
		var e *Error
		switch {
		case errors.As(err, &e):
			obs.UpstreamCalls.Inc(e.Code)
			return nil, err
		case err != nil:
			obs.UpstreamCalls.Inc("gateway_error")
			return nil, err
		case out.IsError:
			obs.UpstreamCalls.Inc("tool_error")
		default:
			obs.UpstreamCalls.Inc("ok")
		}
		return out, nil
	}
}

func (s *Service) call(ctx context.Context, tenant string, t store.Tool, args json.RawMessage) (*tools.MCPResult, error) {
	// Read on every call: a new credential or a switched-off server counts at once.
	target, enabled, _, err := s.target(ctx, tenant, t.UpstreamID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !enabled) {
		return nil, &Error{Code: tools.CodeUpstreamUnavailable, msg: "the MCP server was removed or switched off"}
	}
	if err != nil {
		return nil, err
	}
	if target.RunnerID != "" {
		return s.callRunner(ctx, tenant, target.RunnerID, t, args)
	}
	out, err := s.client.Call(ctx, target, t.UpstreamName, args)
	s.recordOAuthReject(ctx, tenant, t.UpstreamID, target, err)
	return out, err
}

func (s *Service) target(ctx context.Context, tenant, id string) (t Target, enabled bool, version time.Time, err error) {
	var header *string
	var kind string
	var sealed []byte
	err = s.pool.QueryRow(ctx, `
		SELECT COALESCE(url, ''), auth_header, credential_sealed, enabled, updated_at, COALESCE(runner_id::text, ''), auth_kind FROM mcp_upstreams
		WHERE id = $1::uuid AND tenant_id = $2`, id, tenant).Scan(&t.URL, &header, &sealed, &enabled, &version, &t.RunnerID, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, false, version, store.ErrNotFound
	}
	if err != nil {
		return t, false, version, fmt.Errorf("read server: %w", err)
	}
	t.ID = id
	if !enabled {
		return t, enabled, version, nil
	}
	if kind == AuthOAuth {
		value, err := s.oauthAccess(ctx, tenant, id, t.URL)
		t.Header, t.Value, t.OAuth = "Authorization", "Bearer "+value, true
		return t, enabled, version, err
	}
	if header != nil {
		// The key this gateway has is not the one that sealed it: only a
		// person can fix that, by sending the credential again.
		unreadable := &Error{Code: tools.CodeUpstreamAuth, msg: "Conduit can't read the stored credential. Enter it again."}
		if s.box == nil {
			return t, enabled, version, unreadable
		}
		if sealed == nil {
			return t, enabled, version, &Error{Code: tools.CodeUpstreamAuth, msg: "This server has no credential yet. Add one (conduit server set-credential)."}
		}
		value, err := s.box.Open(sealed, sealFor(tenant, id))
		if err != nil {
			return t, enabled, version, unreadable
		}
		t.Header, t.Value = *header, string(value)
	}
	return t, enabled, version, nil
}

// spec is a tool's definition as its server gives it, cleaned for people.
type spec struct {
	Hash         string          `json:"spec_hash"`
	Title        *string         `json:"title"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"input_schema"`
	ReadOnlyHint bool            `json:"read_only_hint"`
	name         string
}

// Skipped is a tool that was not imported, and why.
type Skipped struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// Synced is what one sync did.
type Synced struct {
	Added   int       `json:"added"`
	Changed int       `json:"changed"`
	Removed int       `json:"removed"`
	Skipped []Skipped `json:"skipped"`
}

// read makes a listed tool's spec. The hash is over what the server sent,
// not over the cleaned text, so no change can hide in what cleaning removes.
func read(t *sdk.Tool) (spec, error) {
	schema, err := json.Marshal(t.InputSchema)
	if err != nil {
		return spec{}, errors.New("its input schema is not JSON")
	}
	whole, err := json.Marshal(map[string]any{"name": t.Name, "title": t.Title, "description": t.Description,
		"input_schema": t.InputSchema, "annotations": t.Annotations})
	if err != nil {
		return spec{}, errors.New("its definition is not JSON")
	}
	sum := sha256.Sum256(whole)
	out := spec{Hash: hex.EncodeToString(sum[:]), Description: cleanText(t.Description), InputSchema: schema, name: t.Name}
	title := t.Title
	if t.Annotations != nil {
		out.ReadOnlyHint = t.Annotations.ReadOnlyHint
		if title == "" {
			title = t.Annotations.Title
		}
	}
	if title = clip(cleanText(title), 200); title != "" {
		out.Title = &title
	}
	var object struct {
		Type string `json:"type"`
	}
	switch {
	case t.Name == "" || len(t.Name) > 128 || t.Name != cleanText(t.Name):
		return out, errors.New("its name is empty, longer than 128 bytes or has unprintable characters")
	case len(out.Description) > maxDescription:
		return out, fmt.Errorf("its description is longer than %d bytes", maxDescription)
	case len(schema) > maxSchema:
		return out, fmt.Errorf("its input schema is larger than %d bytes", maxSchema)
	case bytes.Contains(schema, []byte(`\u0000`)):
		return out, errors.New("its input schema has a NUL character")
	case json.Unmarshal(schema, &object) != nil || object.Type != "object":
		return out, errors.New("its input schema is not of type object")
	}
	if err := tools.CheckSchema(schema); err != nil {
		return out, errors.New("its input schema can't be used: " + clip(cleanText(err.Error()), 200))
	}
	return out, nil
}

// listing is everything a server offers. Complete is false when it was cut
// short: then a tool that isn't in it may still exist.
type listing struct {
	specs    []spec
	skipped  []Skipped
	complete bool
}

func (c *Client) list(ctx context.Context, t Target) (listing, error) {
	cn := c.conn(t)
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	out := listing{skipped: []Skipped{}}
	s, err := c.open(ctx, cn)
	if err != nil {
		return out, err
	}
	seen, cursors, cursor := map[string]bool{}, map[string]bool{}, ""
	for range maxPages {
		st := &exchange{}
		page, err := s.ListTools(context.WithValue(ctx, exchangeKey{}, st), &sdk.ListToolsParams{Cursor: cursor})
		if err != nil {
			cn.drop(s)
			switch status := st.status.Load(); {
			case status == 401 || status == 403:
				return out, cn.fail(tools.CodeUpstreamAuth, false, fmt.Errorf("HTTP %d", status))
			case status == 0 || status == 429 || status >= 500:
				return out, cn.fail(tools.CodeUpstreamUnavailable, false, err)
			}
			return out, cn.fail(tools.CodeUpstreamProtocol, false, err)
		}
		for _, t := range page.Tools {
			if len(seen) == maxTools {
				return out, nil
			}
			if seen[t.Name] {
				continue
			}
			seen[t.Name] = true
			sp, err := read(t)
			if err != nil {
				out.skipped = append(out.skipped, Skipped{Name: clip(cleanText(t.Name), 128), Reason: err.Error()})
				continue
			}
			out.specs = append(out.specs, sp)
		}
		if page.NextCursor == "" {
			out.complete = true
			return out, nil
		}
		if cursors[page.NextCursor] {
			return out, nil // it would go round for ever
		}
		cursors[page.NextCursor], cursor = true, page.NextCursor
	}
	return out, nil
}

var notNameChar = regexp.MustCompile(`[^a-z0-9_]`)

// toolName is the name a tool gets here (contract K-1). suffixed names carry
// six digits of the original's hash.
func toolName(slug, original string, suffixed bool) string {
	name := slug + "__" + notNameChar.ReplaceAllString(strings.ToLower(original), "_")
	if !suffixed && len(name) <= maxToolName {
		return name
	}
	sum := sha256.Sum256([]byte(original))
	suffix := "_" + hex.EncodeToString(sum[:])[:6]
	return name[:min(len(name), maxToolName-len(suffix))] + suffix
}

// Add saves a server and reads its tools. A server that can't be reached is
// saved all the same: the error is then an *Error and the id is set.
func (s *Service) Add(ctx context.Context, tenant string, in Input, by adminlog.Actor) (string, Synced, error) {
	id, err := s.create(ctx, tenant, in, by)
	if err != nil {
		return "", Synced{}, err
	}
	if in.Auth.Kind == AuthOAuth {
		return id, Synced{Skipped: []Skipped{}}, nil
	}
	out, err := s.sync(ctx, tenant, id)
	return id, out, err
}

// SyncNow reads a server's tools because a person asked.
func (s *Service) SyncNow(ctx context.Context, tenant, id string) (Synced, error) {
	if !uuidPattern.MatchString(id) {
		return Synced{}, store.ErrNotFound
	}
	var ok bool
	err := s.pool.QueryRow(ctx, `
		WITH claimed AS (
			UPDATE mcp_upstreams SET lease_until = now() + make_interval(secs => $3)
			WHERE id = $1::uuid AND tenant_id = $2 AND (lease_until IS NULL OR lease_until < now())
				AND (last_synced_at IS NULL OR last_synced_at < now() - make_interval(secs => $4) OR updated_at > last_synced_at)
			RETURNING 1)
		SELECT EXISTS (SELECT 1 FROM claimed) FROM mcp_upstreams WHERE id = $1::uuid AND tenant_id = $2`,
		id, tenant, syncLease.Seconds(), syncPause.Seconds()).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return Synced{}, store.ErrNotFound
	}
	if err != nil {
		return Synced{}, fmt.Errorf("sync server: %w", err)
	}
	if !ok {
		return Synced{}, ErrSyncing
	}
	return s.sync(ctx, tenant, id)
}

// sync lists a claimed server's tools, outside any transaction, and applies
// the difference in one. The server's own failure ends up in its status, and
// is returned too.
func (s *Service) sync(ctx context.Context, tenant, id string) (Synced, error) {
	target, enabled, version, listErr := s.target(ctx, tenant, id)
	if target.RunnerID != "" {
		return s.syncRunnerNow(ctx, tenant, target.RunnerID, id)
	}
	if listErr == nil && !enabled {
		return Synced{}, invalid("Enable this server before syncing it.")
	}
	var e *Error
	if listErr != nil && !errors.As(listErr, &e) {
		return Synced{}, listErr
	}
	found := listing{skipped: []Skipped{}}
	if listErr == nil {
		found, listErr = s.client.list(ctx, target)
		s.recordOAuthReject(ctx, tenant, id, target, listErr)
	}
	// The person who asked may be gone; what was read still counts.
	ctx = context.WithoutCancel(ctx)
	status, note := StatusOK, (*string)(nil)
	if errors.As(listErr, &e) {
		msg := e.msg
		note = &msg
		switch e.Code {
		case tools.CodeUpstreamAuth:
			status = StatusAuthFailed
		case tools.CodeUpstreamProtocol:
			status = StatusInvalid
		default:
			status = StatusUnreachable
		}
		obs.UpstreamSyncs.Inc(e.Code)
	} else {
		if !found.complete {
			msg := fmt.Sprintf("Read only the first %d tools: the server offers more than Conduit imports, or its list doesn't end.", len(found.specs))
			note = &msg
		}
		obs.UpstreamSyncs.Inc("ok")
	}
	out := Synced{Skipped: found.skipped}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var slug string
		// Jitter, so servers added together don't sync together for ever.
		next := s.interval.Seconds() * (0.9 + 0.2*rand.Float64())
		err := tx.QueryRow(ctx, `
			UPDATE mcp_upstreams SET status = $4, last_error = $5, last_synced_at = now(), lease_until = NULL,
				next_sync_at = now() + make_interval(secs => $6)
			WHERE id = $1::uuid AND tenant_id = $2 AND updated_at = $3 RETURNING slug`,
			id, tenant, version, status, note, next).Scan(&slug)
		if errors.Is(err, pgx.ErrNoRows) {
			return errOutdated
		}
		if err != nil || listErr != nil {
			return err
		}
		return s.apply(ctx, tx, tenant, id, slug, found, &out)
	})
	if errors.Is(err, errOutdated) {
		return Synced{}, ErrSyncing // changed or deleted meanwhile; the next sync reads the new one
	}
	if err != nil {
		return Synced{}, fmt.Errorf("save server's tools: %w", err)
	}
	s.changed(tenant)
	return out, listErr
}

var errOutdated = errors.New("server changed during its sync")

func (s *Service) apply(ctx context.Context, tx pgx.Tx, tenant, id, slug string, found listing, out *Synced) error {
	type known struct{ name, live, state string }
	have, names := map[string]known{}, map[string]bool{}
	rows, err := tx.Query(ctx, `
		SELECT t.upstream_name, t.name, `+store.ToolLiveHashSQL+`, t.review_state FROM tools t
		WHERE t.tenant_id = $1 AND t.upstream_id = $2::uuid ORDER BY t.name FOR UPDATE`, tenant, id)
	if err != nil {
		return err
	}
	if _, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (struct{}, error) {
		var original string
		var k known
		err := r.Scan(&original, &k.name, &k.live, &k.state)
		have[original], names[k.name] = k, true
		return struct{}{}, err
	}); err != nil {
		return err
	}
	// Two new tools that shorten to one name both get a suffix, so neither
	// name depends on the order they were listed in.
	wants := map[string]int{}
	for _, sp := range found.specs {
		if _, ok := have[sp.name]; !ok {
			wants[toolName(slug, sp.name, false)]++
		}
	}
	// A known tool whose new definition was skipped is not listed: what was
	// reviewed is gone, and what replaced it can't be used.
	listed := map[string]bool{}
	for _, sp := range found.specs {
		listed[sp.name] = true
		pending, err := json.Marshal(sp)
		if err != nil {
			return err
		}
		k, ok := have[sp.name]
		switch {
		case !ok:
			name := toolName(slug, sp.name, false)
			if wants[name] > 1 || names[name] {
				name = toolName(slug, sp.name, true)
			}
			if names[name] {
				out.Skipped = append(out.Skipped, Skipped{Name: sp.name, Reason: "its name is too close to another tool's"})
				continue
			}
			names[name] = true
			if _, err := tx.Exec(ctx, `
				INSERT INTO tools (tenant_id, kind, upstream_id, name, upstream_name, title, description, input_schema, risk,
					spec_hash, review_state, read_only_hint)
				VALUES ($1, 'mcp', $2::uuid, $3, $4, $5, $6, $7, 'high', $8, 'new', $9)`,
				tenant, id, name, sp.name, sp.Title, sp.Description, sp.InputSchema, sp.Hash, sp.ReadOnlyHint); err != nil {
				return fmt.Errorf("add %s: %w", name, err)
			}
			out.Added++
		case k.live != sp.Hash:
			// Back to the reviewed definition is no change to review, unless
			// nobody had reviewed the tool, or it had gone.
			if _, err := tx.Exec(ctx, `
				UPDATE tools SET updated_at = now(),
					pending_spec = CASE WHEN spec_hash = $3 THEN NULL ELSE $4::jsonb END,
					review_state = CASE WHEN review_state = 'new' THEN 'new'
						WHEN spec_hash = $3 AND review_state <> 'removed' THEN 'ok' ELSE 'changed' END
				WHERE tenant_id = $1 AND name = $2`, tenant, k.name, sp.Hash, pending); err != nil {
				return fmt.Errorf("change %s: %w", k.name, err)
			}
			out.Changed++
		case k.state == store.ReviewRemoved:
			if _, err := tx.Exec(ctx, `UPDATE tools SET review_state = 'changed', updated_at = now() WHERE tenant_id = $1 AND name = $2`,
				tenant, k.name); err != nil {
				return err
			}
			out.Changed++
		}
	}
	if !found.complete {
		return nil
	}
	gone := []string{}
	for original, k := range have {
		if !listed[original] && k.state != store.ReviewRemoved {
			gone = append(gone, k.name)
		}
	}
	if len(gone) == 0 {
		return nil
	}
	out.Removed = len(gone)
	_, err = tx.Exec(ctx, `UPDATE tools SET review_state = 'removed', updated_at = now() WHERE tenant_id = $1 AND name = ANY($2)`, tenant, gone)
	return err
}

// Run keeps every workspace's servers in sync until ctx ends. Any number of
// gateways share the work.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	var pruned time.Time
	for {
		if time.Since(pruned) >= time.Hour {
			if _, err := s.pool.Exec(ctx, `DELETE FROM upstream_oauth_states WHERE expires_at < now()`); err != nil && ctx.Err() == nil {
				s.log.Warn("could not prune OAuth sign-ins")
			}
			if _, err := s.pool.Exec(ctx, `DELETE FROM runner_claims WHERE claimed_at < now()-interval '1 day'`); err != nil && ctx.Err() == nil {
				s.log.Warn("could not prune runner claims")
			}
			pruned = time.Now()
		}
		if err := s.SyncDue(ctx); err != nil && ctx.Err() == nil {
			s.log.Error("sync MCP servers", "error", err)
		}
		s.client.CloseIdle()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// SyncDue syncs the servers whose time has come, a batch at a time.
func (s *Service) SyncDue(ctx context.Context) error {
	for ctx.Err() == nil {
		rows, err := s.pool.Query(ctx, `
			UPDATE mcp_upstreams u SET lease_until = now() + make_interval(secs => $1)
			FROM (SELECT id FROM mcp_upstreams
				WHERE enabled AND transport='http'
					AND (auth_kind <> 'oauth' OR EXISTS (SELECT 1 FROM upstream_oauth o WHERE o.upstream_id=mcp_upstreams.id AND NOT o.failed))
					AND next_sync_at <= now() AND (lease_until IS NULL OR lease_until < now())
				ORDER BY next_sync_at LIMIT $2 FOR UPDATE SKIP LOCKED) due
			WHERE u.id = due.id RETURNING u.id::text, u.tenant_id`, syncLease.Seconds(), syncBatch)
		if err != nil {
			return err
		}
		type row struct{ ID, Tenant string }
		due, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
		if err != nil {
			return err
		}
		done := make(chan struct{})
		for _, d := range due {
			go func() {
				defer func() {
					if v := recover(); v != nil {
						s.log.Error("panic syncing an MCP server", "panic", fmt.Sprint(v), "server", d.ID)
					}
					done <- struct{}{}
				}()
				_, err := s.sync(ctx, d.Tenant, d.ID)
				var e *Error
				if err != nil && !errors.As(err, &e) && !errors.Is(err, ErrSyncing) && ctx.Err() == nil {
					s.log.Error("sync an MCP server", "error", err, "server", d.ID, "tenant", d.Tenant)
				}
			}()
		}
		for range due {
			<-done
		}
		if len(due) < syncBatch {
			return nil
		}
	}
	return nil
}
