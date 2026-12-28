package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type fakeLoader struct {
	mu    sync.Mutex
	rows  map[string][]store.Tool
	err   error
	loads atomic.Int32
	// during runs inside a load, after the rows were read.
	during func()
}

func (f *fakeLoader) TenantTools(_ context.Context, tenant string) ([]store.Tool, error) {
	f.loads.Add(1)
	f.mu.Lock()
	rows, err, during := f.rows[tenant], f.err, f.during
	f.mu.Unlock()
	if during != nil {
		during()
	}
	return rows, err
}

func (f *fakeLoader) set(tenant string, rows ...store.Tool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows[tenant] = rows
}

func own(name, schema string) store.Tool {
	return store.Tool{Name: name, InputSchema: json.RawMessage(schema), Risk: "low", Enabled: true,
		Kind: store.ToolMCP, ReviewState: store.ReviewOK, UpstreamName: name}
}

func bindAll(store.Tool) tools.Func {
	return func(context.Context, retrieval.Scope, json.RawMessage) (any, error) { return "ran", nil }
}

func catalog(t *testing.T, l tools.Loader, bind tools.Binder, ttl time.Duration) *tools.TenantCatalog {
	t.Helper()
	reg, err := tools.NewRegistry([]store.Tool{{Name: "echo", InputSchema: json.RawMessage(`{"type":"object"}`), Risk: "low", Enabled: true}},
		map[string]tools.Func{"echo": bindAll(store.Tool{})}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	return tools.NewCatalog(reg, l, bind, ttl, quiet)
}

func has(t *testing.T, c tools.Catalog, tenant, name string) bool {
	t.Helper()
	_, ok, err := c.Lookup(context.Background(), tenant, name)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestCatalogIsPerWorkspace(t *testing.T) {
	l := &fakeLoader{rows: map[string][]store.Tool{"a": {own("github__search", `{"type":"object"}`)}}}
	c := catalog(t, l, bindAll, time.Hour)
	if !has(t, c, "a", "echo") || !has(t, c, "b", "echo") || l.loads.Load() != 0 {
		t.Fatalf("built-in tools must need no load (%d)", l.loads.Load())
	}
	if !has(t, c, "a", "github__search") || has(t, c, "b", "github__search") || has(t, c, "", "github__search") {
		t.Fatal("a workspace's tool is its own")
	}
	// Any number of made-up names costs one load per workspace.
	for range 50 {
		has(t, c, "a", "github__nope")
	}
	if n := l.loads.Load(); n != 2 {
		t.Fatalf("loads = %d, want 2", n)
	}
}

func TestCatalogLeavesOutWhatCannotRun(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(secret, []byte(`{"type":"object"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	off, gone, fresh := own("s__off", `{}`), own("s__gone", `{}`), own("s__fresh", `{}`)
	off.Enabled, gone.ReviewState, fresh.ReviewState = false, store.ReviewRemoved, store.ReviewNew
	l := &fakeLoader{rows: map[string][]store.Tool{"a": {
		off, gone, fresh,
		own("s__broken", `{"type":"nonsense"}`),
		own("s__file", `{"$ref":"file://`+secret+`"}`),
		own("s__http", `{"$ref":"http://169.254.169.254/latest"}`),
		own("s__good", `{"type":"object","properties":{"q":{"$ref":"#/$defs/q"}},"$defs":{"q":{"type":"string"}}}`),
	}}}
	c := catalog(t, l, bindAll, time.Hour)
	for name, want := range map[string]bool{"s__off": false, "s__gone": false, "s__broken": false, "s__file": false,
		"s__http": false, "s__good": true, "s__fresh": true} {
		if has(t, c, "a", name) != want {
			t.Errorf("%s: callable %v, want %v", name, !want, want)
		}
	}
	// Low risk is what the row says; nobody has reviewed it.
	if e, _, _ := c.Lookup(context.Background(), "a", "s__fresh"); e.Risk != "high" {
		t.Errorf("unreviewed tool has risk %s", e.Risk)
	}
	if has(t, catalog(t, l, nil, time.Hour), "a", "s__good") {
		t.Error("a tool this gateway can't run is offered")
	}
}

func TestCatalogFailsClosedAndRecovers(t *testing.T) {
	l := &fakeLoader{rows: map[string][]store.Tool{"a": {own("s__t", `{}`)}}, err: errors.New("db down")}
	c := catalog(t, l, bindAll, time.Hour)
	if _, ok, err := c.Lookup(context.Background(), "a", "s__t"); err == nil || ok {
		t.Fatalf("lookup with the database down: %v %v", ok, err)
	}
	l.mu.Lock()
	l.err = nil
	l.mu.Unlock()
	if !has(t, c, "a", "s__t") {
		t.Fatal("a failed load was cached")
	}
}

func TestCatalogInvalidateBeatsALoadInFlight(t *testing.T) {
	l := &fakeLoader{rows: map[string][]store.Tool{"a": {own("s__old", `{}`)}}}
	c := catalog(t, l, bindAll, time.Hour)
	// The write commits after the load read the old rows.
	l.during = func() {
		l.mu.Lock()
		l.during = nil
		l.mu.Unlock()
		l.set("a", own("s__new", `{}`))
		c.Invalidate("a")
	}
	has(t, c, "a", "s__old")
	if has(t, c, "a", "s__old") || !has(t, c, "a", "s__new") {
		t.Fatal("the stale load was kept")
	}
}

func TestCatalogSharesConcurrentLoads(t *testing.T) {
	release := make(chan struct{})
	l := &fakeLoader{rows: map[string][]store.Tool{"a": {own("s__t", `{}`)}}, during: func() { <-release }}
	c := catalog(t, l, bindAll, time.Hour)
	// The caller that starts the load hangs up; the others still get it.
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var failed atomic.Int32
	look := func(ctx context.Context) {
		defer wg.Done()
		if _, ok, err := c.Lookup(ctx, "a", "s__t"); err != nil || !ok {
			failed.Add(1)
		}
	}
	wg.Add(1)
	go look(ctx)
	for l.loads.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	for range 10 {
		wg.Add(1)
		go look(context.Background())
	}
	cancel()
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if failed.Load() != 0 || l.loads.Load() != 1 {
		t.Fatalf("%d failed, %d loads", failed.Load(), l.loads.Load())
	}
}
