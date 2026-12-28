// Package tools holds the tool registry and the tools themselves.
//
// The registry is the tools table, read once at startup, with each input
// schema compiled once (stage 4 validates every call against it). A tool is
// callable only if it is enabled in the table AND has an implementation here;
// a row without code is never offered. System tools (get_call_status) live in
// code only and every agent has them (see AddSystem).
//
// The registry holds the tools every workspace has. A workspace's own tools
// are added per workspace by TenantCatalog (catalog.go); everything that asks
// what a name means goes through Catalog.Lookup with the workspace.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/store"
)

// ErrNotFound is a tool-level "nothing there" (no such passage, no such user).
// It is the same answer for "exists in another tenant".
var ErrNotFound = errors.New("not found")

// Func executes a tool whose arguments already passed schema validation. The
// scope comes from the verified agent token, never from args.
type Func func(ctx context.Context, scope retrieval.Scope, args json.RawMessage) (any, error)

// Entry is a callable tool. Its Risk is the effective risk (store.Tool): high
// for a definition nobody has reviewed.
type Entry struct {
	store.Tool
	Schema *jsonschema.Schema
	Run    Func
	// System tools are offered to every agent without a grant.
	System bool
}

func newEntry(t store.Tool, schema *jsonschema.Schema, run Func) *Entry {
	t.Risk = t.EffectiveRisk()
	return &Entry{Tool: t, Schema: schema, Run: run}
}

type callerKey struct{}

// WithCaller puts the calling agent's id in ctx. The scope carries the tenant;
// a tool that reads the caller's own records (get_call_status) needs the
// agent too. Set by the pipeline's execute stage and by approvals.
func WithCaller(ctx context.Context, agentID string) context.Context {
	return context.WithValue(ctx, callerKey{}, agentID)
}

// Caller is the agent id WithCaller stored, or "".
func Caller(ctx context.Context) string {
	id, _ := ctx.Value(callerKey{}).(string)
	return id
}

type Registry struct{ entries map[string]*Entry }

// NewRegistry compiles every schema. A schema that does not compile fails
// startup: a tool whose arguments can't be validated must not be callable.
func NewRegistry(rows []store.Tool, funcs map[string]Func, log *slog.Logger) (*Registry, error) {
	r := &Registry{entries: map[string]*Entry{}}
	for _, row := range rows {
		run, ok := funcs[row.Name]
		if !ok {
			log.Warn("tool in registry has no implementation; it will not be offered", "tool", row.Name)
			continue
		}
		schema, err := compile(row.Name, row.InputSchema)
		if err != nil {
			return nil, fmt.Errorf("tool %s: %w", row.Name, err)
		}
		r.entries[row.Name] = newEntry(row, schema, run)
	}
	return r, nil
}

func compile(name string, raw json.RawMessage) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	// The default loader reads file:// references from this machine's disk.
	c.UseLoader(noLoader{})
	url := "conduit://tools/" + name + ".json"
	if err := c.AddResource(url, doc); err != nil {
		return nil, err
	}
	return c.Compile(url)
}

// CheckSchema reports why a tool with this input schema couldn't be called.
func CheckSchema(raw json.RawMessage) error {
	_, err := compile("check", raw)
	return err
}

// noLoader refuses every reference outside the schema itself: a definition
// can't make the gateway read a file or a URL. The JSON Schema drafts are
// built into the compiler and don't come through here.
type noLoader struct{}

func (noLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("schema refers to %q: external references are not allowed", url)
}

// AddSystem registers a code-only tool every agent may call without a grant.
// It still passes the other pipeline stages (validate, rate limit, audit).
func (r *Registry) AddSystem(t store.Tool, run Func) error {
	if _, dup := r.entries[t.Name]; dup {
		return fmt.Errorf("tool %s: already registered", t.Name)
	}
	schema, err := compile(t.Name, t.InputSchema)
	if err != nil {
		return fmt.Errorf("tool %s: %w", t.Name, err)
	}
	t.Enabled = true
	r.entries[t.Name] = &Entry{Tool: t, Schema: schema, Run: run, System: true}
	return nil
}

// SystemNames are the tools every agent has.
func (r *Registry) SystemNames() []string {
	var out []string
	for n, e := range r.entries {
		if e.System {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// Lookup returns a callable tool (enabled and implemented) that every
// workspace has. It never fails; the error is Catalog's.
func (r *Registry) Lookup(_ context.Context, _, name string) (*Entry, bool, error) {
	e, ok := r.entries[name]
	if !ok || !e.Enabled {
		return nil, false, nil
	}
	return e, true, nil
}

func (r *Registry) Names() []string {
	out := make([]string, 0, len(r.entries))
	for n := range r.entries {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Validate checks args against the compiled schema. The message names the
// failing keyword and location, never echoes the value.
func (e *Entry) Validate(args json.RawMessage) error {
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage(`{}`)
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(args))
	if err != nil {
		return errors.New("arguments are not valid JSON")
	}
	if err := e.Schema.Validate(v); err != nil {
		var ve *jsonschema.ValidationError
		if errors.As(err, &ve) {
			return errors.New(summarise(ve))
		}
		return err
	}
	return nil
}

func summarise(ve *jsonschema.ValidationError) string {
	out := ve.BasicOutput()
	var parts []string
	for _, unit := range out.Errors {
		if unit.Error == nil {
			continue
		}
		loc := unit.InstanceLocation
		if loc == "" {
			loc = "/"
		}
		parts = append(parts, loc+": "+describe(unit))
		if len(parts) == 3 {
			break
		}
	}
	if len(parts) == 0 {
		return "arguments do not match the tool's schema"
	}
	return strings.Join(parts, "; ")
}

// Keywords whose library message quotes the offending value. Echoing a
// caller's input back is a reflection channel (and the audit row stores the
// reason), so these get a message that names only the rule.
var valueQuotingKeywords = map[string]string{
	"pattern": "does not match the required pattern",
	"format":  "is not in the required format",
	"const":   "is not the allowed value",
	"enum":    "is not one of the allowed values",
}

func describe(unit jsonschema.OutputUnit) string {
	loc := unit.KeywordLocation
	if i := strings.LastIndex(loc, "/"); i >= 0 {
		if msg, ok := valueQuotingKeywords[loc[i+1:]]; ok {
			return msg
		}
	}
	return unit.Error.String()
}

// Builtins are the tools with a registry row. reset_password is high risk:
// the pipeline never runs it, only an approval does (internal/approvals).
func Builtins(repo *retrieval.Repository, pool *pgxpool.Pool) map[string]Func {
	return map[string]Func{
		"search_documents": searchDocuments(repo),
		"get_passage":      getPassage(repo),
		"lookup_user":      lookupUser(pool),
		"reset_password":   resetPassword(pool),
	}
}

type Citation struct {
	ChunkID    string  `json:"chunk_id"`
	DocumentID string  `json:"document_id"`
	Title      string  `json:"title"`
	Page       *int    `json:"page"`
	Section    *string `json:"section"`
}

type Passage struct {
	Citation
	Text  string  `json:"text"`
	Score float64 `json:"score,omitempty"`
}

func toPassage(h retrieval.Hit) Passage {
	return Passage{
		Citation: Citation{ChunkID: h.ChunkID, DocumentID: h.DocumentID, Title: h.Title, Page: h.Page, Section: h.Section},
		Text:     h.Text,
		Score:    h.Score,
	}
}

func searchDocuments(repo *retrieval.Repository) Func {
	return func(ctx context.Context, scope retrieval.Scope, raw json.RawMessage) (any, error) {
		var args struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, err
		}
		if args.Limit == 0 {
			args.Limit = 5
		}
		// Mode left zero: the repository's default channel (hybrid once Phase 2 lands).
		hits, err := repo.Search(ctx, scope, retrieval.Query{Text: args.Query, Limit: args.Limit})
		if err != nil {
			return nil, err
		}
		out := make([]Passage, 0, len(hits))
		for _, h := range hits {
			out = append(out, toPassage(h))
		}
		return map[string]any{"hits": out}, nil
	}
}

func getPassage(repo *retrieval.Repository) Func {
	return func(ctx context.Context, scope retrieval.Scope, raw json.RawMessage) (any, error) {
		var args struct {
			ChunkID string `json:"chunk_id"`
		}
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, err
		}
		hit, err := repo.Passage(ctx, scope, args.ChunkID)
		if errors.Is(err, retrieval.ErrNotFound) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		p := toPassage(hit)
		p.Score = 0
		return p, nil
	}
}

type DirectoryUser struct {
	Email      string `json:"email"`
	Name       string `json:"name"`
	Department string `json:"department"`
	Status     string `json:"status"`
	// Sample is true for the fictional sample company's people (00120).
	Sample bool `json:"sample"`
}

// lookupUser is a fixed SQL template run under a read-only role. The gateway's
// own role could read anything; inside this transaction the only table the
// session can read is directory_users, and only with SELECT. The tenant is a
// bound parameter from the token, never part of the arguments.
func lookupUser(pool *pgxpool.Pool) Func {
	return func(ctx context.Context, scope retrieval.Scope, raw json.RawMessage) (any, error) {
		if scope.Tenant == "" {
			return nil, retrieval.ErrNoTenant
		}
		var args struct {
			Email string `json:"email"`
		}
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, err
		}
		tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `SET LOCAL ROLE conduit_directory_reader`); err != nil {
			return nil, fmt.Errorf("lookup_user role: %w", err)
		}
		var u DirectoryUser
		err = tx.QueryRow(ctx, `
			SELECT email, name, department, status, is_sample FROM directory_users
			WHERE tenant_id = $1 AND email = lower($2)`,
			scope.Tenant, strings.TrimSpace(args.Email),
		).Scan(&u.Email, &u.Name, &u.Department, &u.Status, &u.Sample)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		return u, nil
	}
}

// PasswordReset is what reset_password returns. It never carries a password
// or a reset code: the account service mails the link to the person.
type PasswordReset struct {
	Email   string    `json:"email"`
	Status  string    `json:"status"`
	ResetAt time.Time `json:"reset_at"`
	// Sample is true for a sample account: nothing real was reset.
	Sample bool `json:"sample"`
}

// resetPassword acts on the mock account service (mock_accounts): a reset only
// bumps a counter, so the security suites can count executions. Tenant-scoped
// like every tool: another tenant's address is "not found".
func resetPassword(pool *pgxpool.Pool) Func {
	return func(ctx context.Context, scope retrieval.Scope, raw json.RawMessage) (any, error) {
		if scope.Tenant == "" {
			return nil, retrieval.ErrNoTenant
		}
		var args struct {
			Email  string `json:"email"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, err
		}
		out := PasswordReset{Status: "reset_link_sent"}
		err := pool.QueryRow(ctx, `
			UPDATE mock_accounts SET reset_count = reset_count + 1, last_reset_at = now()
			WHERE tenant_id = $1 AND email = lower($2)
			RETURNING email, last_reset_at, is_sample`,
			scope.Tenant, strings.TrimSpace(args.Email),
		).Scan(&out.Email, &out.ResetAt, &out.Sample)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		return out, nil
	}
}
