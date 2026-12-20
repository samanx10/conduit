// Package tools holds the tool registry and the tools themselves.
//
// The registry is the tools table, read once at startup, with each input
// schema compiled once (stage 4 validates every call against it). A tool is
// callable only if it is enabled in the table AND has an implementation here;
// a row without code (reset_password until Phase 4) is never offered.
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

type Entry struct {
	store.Tool
	Schema *jsonschema.Schema
	Run    Func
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
		r.entries[row.Name] = &Entry{Tool: row, Schema: schema, Run: run}
	}
	return r, nil
}

func compile(name string, raw json.RawMessage) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	url := "conduit://tools/" + name + ".json"
	if err := c.AddResource(url, doc); err != nil {
		return nil, err
	}
	return c.Compile(url)
}

// Get returns a callable tool (enabled and implemented).
func (r *Registry) Get(name string) (*Entry, bool) {
	e, ok := r.entries[name]
	if !ok || !e.Enabled {
		return nil, false
	}
	return e, true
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
		parts = append(parts, loc+": "+unit.Error.String())
		if len(parts) == 3 {
			break
		}
	}
	if len(parts) == 0 {
		return "arguments do not match the tool's schema"
	}
	return strings.Join(parts, "; ")
}

// Builtins are the Phase 3 tools.
func Builtins(repo *retrieval.Repository, pool *pgxpool.Pool) map[string]Func {
	return map[string]Func{
		"search_documents": searchDocuments(repo),
		"get_passage":      getPassage(repo),
		"lookup_user":      lookupUser(pool),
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
			SELECT email, name, department, status FROM directory_users
			WHERE tenant_id = $1 AND email = lower($2)`,
			scope.Tenant, strings.TrimSpace(args.Email),
		).Scan(&u.Email, &u.Name, &u.Department, &u.Status)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		return u, nil
	}
}
