package tools

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/samanx10/conduit/gateway/internal/store"
)

// Catalog answers what a tool name means in one workspace. A lookup error
// means "can't tell", which callers must treat as a failure and never as
// "no such tool" or as permission.
type Catalog interface {
	Lookup(ctx context.Context, tenant, name string) (*Entry, bool, error)
	SystemNames() []string
}

// Loader reads a workspace's own tools (store.Store).
type Loader interface {
	TenantTools(ctx context.Context, tenant string) ([]store.Tool, error)
}

// Binder gives a workspace tool its implementation, or nil when this gateway
// has none for it; the tool is then unavailable, like a registry row with no
// code.
type Binder func(t store.Tool) Func

// DefaultCatalogTTL is how stale another gateway's view of a workspace's
// tools may be, the same as its approval policies.
const DefaultCatalogTTL = 10 * time.Second

const (
	// maxCachedTenants bounds the cache; past it, it starts over.
	maxCachedTenants = 10000
	loadTimeout      = 5 * time.Second
)

// ownSeparator is in every workspace tool's name and in no built-in's (a
// CHECK in migration 00220), so most lookups never touch the cache.
const ownSeparator = "__"

// TenantCatalog is the registry plus each workspace's own tools. Those are
// cached per workspace; the cache is dropped on every write through this
// gateway (Invalidate).
type TenantCatalog struct {
	*Registry
	loader Loader
	bind   Binder
	ttl    time.Duration
	log    *slog.Logger
	loads  singleflight.Group

	mu    sync.Mutex
	cache map[string]tenantTools
	// dropped is when each workspace was last invalidated: a load that
	// started before then may have read the old rows and is not kept.
	dropped map[string]time.Time
}

type tenantTools struct {
	at      time.Time
	entries map[string]*Entry
}

var (
	_ Catalog = (*Registry)(nil)
	_ Catalog = (*TenantCatalog)(nil)
)

// NewCatalog adds workspaces' own tools to registry. A nil bind leaves them
// all unavailable.
func NewCatalog(registry *Registry, loader Loader, bind Binder, ttl time.Duration, log *slog.Logger) *TenantCatalog {
	if ttl <= 0 {
		ttl = DefaultCatalogTTL
	}
	return &TenantCatalog{Registry: registry, loader: loader, bind: bind, ttl: ttl, log: log,
		cache: map[string]tenantTools{}, dropped: map[string]time.Time{}}
}

// Lookup returns a callable tool of the workspace: a built-in or system tool,
// or an enabled one of its own that this gateway can run.
func (c *TenantCatalog) Lookup(ctx context.Context, tenant, name string) (*Entry, bool, error) {
	if !strings.Contains(name, ownSeparator) || tenant == "" {
		return c.Registry.Lookup(ctx, tenant, name)
	}
	own, err := c.tenant(ctx, tenant)
	if err != nil {
		return nil, false, err
	}
	e, ok := own[name]
	return e, ok, nil
}

func (c *TenantCatalog) tenant(ctx context.Context, tenant string) (map[string]*Entry, error) {
	c.mu.Lock()
	hit, ok := c.cache[tenant]
	c.mu.Unlock()
	if ok && time.Since(hit.at) < c.ttl {
		return hit.entries, nil
	}
	// The load is shared, so one caller hanging up must not fail the others.
	v, err, _ := c.loads.Do(tenant, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loadTimeout)
		defer cancel()
		return c.load(ctx, tenant)
	})
	if err != nil {
		return nil, fmt.Errorf("workspace tools: %w", err)
	}
	return v.(map[string]*Entry), nil
}

func (c *TenantCatalog) load(ctx context.Context, tenant string) (map[string]*Entry, error) {
	started := time.Now()
	rows, err := c.loader.TenantTools(ctx, tenant)
	if err != nil {
		return nil, err
	}
	entries := make(map[string]*Entry, len(rows))
	for _, row := range rows {
		if !row.Enabled || row.ReviewState == store.ReviewRemoved || c.bind == nil {
			continue
		}
		run := c.bind(row)
		if run == nil {
			continue
		}
		// One bad definition takes out one tool, never the gateway or the
		// workspace's other tools.
		schema, err := compile(row.Name, row.InputSchema)
		if err != nil {
			c.log.Warn("workspace tool has an unusable input schema; it will not be offered",
				"tenant", tenant, "tool", row.Name, "error", err)
			continue
		}
		entries[row.Name] = newEntry(row, schema, run)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.cache) >= maxCachedTenants || len(c.dropped) >= maxCachedTenants {
		c.cache, c.dropped = map[string]tenantTools{}, map[string]time.Time{}
	}
	if d, ok := c.dropped[tenant]; !ok || started.After(d) {
		c.cache[tenant] = tenantTools{at: started, entries: entries}
	}
	return entries, nil
}

// Invalidate drops a workspace's cached tools (after a write commits).
func (c *TenantCatalog) Invalidate(tenant string) {
	c.mu.Lock()
	delete(c.cache, tenant)
	c.dropped[tenant] = time.Now()
	c.mu.Unlock()
	c.loads.Forget(tenant)
}
