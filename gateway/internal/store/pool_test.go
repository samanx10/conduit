package store

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/samanx10/conduit/gateway/internal/obs"
)

func openWith(t *testing.T, url string, o Options) *Store {
	t.Helper()
	if url == "" {
		t.Skip("DATABASE_URL not set: skipping Postgres integration test")
	}
	st, err := NewWithOptions(context.Background(), url, o)
	if err != nil {
		t.Skipf("database unavailable: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

func show(t *testing.T, st *Store, setting string) string {
	t.Helper()
	var v string
	if err := st.pool.QueryRow(context.Background(), "SHOW "+setting).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestPoolSettingsApplied(t *testing.T) {
	st := openWith(t, os.Getenv("DATABASE_URL"), DefaultOptions())
	if got := show(t, st, "statement_timeout"); got != "5s" {
		t.Fatalf("statement_timeout = %q, want 5s", got)
	}
	if got := show(t, st, "lock_timeout"); got != "2s" {
		t.Fatalf("lock_timeout = %q, want 2s", got)
	}
	if got := st.pool.Config().MaxConns; got != 20 {
		t.Fatalf("MaxConns = %d, want 20", got)
	}

	// allowSlow lifts both for its own transaction only.
	ctx := context.Background()
	tx, err := st.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := allowSlow(ctx, tx, 2*time.Minute, time.Minute); err != nil {
		t.Fatal(err)
	}
	var stmt, lock string
	if err := tx.QueryRow(ctx, `SELECT current_setting('statement_timeout'), current_setting('lock_timeout')`).Scan(&stmt, &lock); err != nil {
		t.Fatal(err)
	}
	if stmt != "2min" || lock != "1min" {
		t.Fatalf("inside allowSlow: %s, %s", stmt, lock)
	}
	_ = tx.Rollback(ctx)
	if got := show(t, st, "statement_timeout"); got != "5s" {
		t.Fatalf("after the transaction: statement_timeout = %q", got)
	}
}

func TestStatementTimeoutStopsALongQueryAndIsCounted(t *testing.T) {
	o := DefaultOptions()
	o.StatementTimeout = 200 * time.Millisecond
	st := openWith(t, os.Getenv("DATABASE_URL"), o)
	before := obs.DependencyErrors.Value("database", "sqlstate_57")
	start := time.Now()
	_, err := st.pool.Exec(context.Background(), `SELECT pg_sleep(3)`)
	if err == nil || !strings.Contains(err.Error(), "statement timeout") {
		t.Fatalf("pg_sleep(3) under a 200 ms timeout: %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the timeout did not cut the query short")
	}
	if got := obs.DependencyErrors.Value("database", "sqlstate_57"); got != before+1 {
		t.Fatalf("sqlstate_57 errors: %v, want %v", got, before+1)
	}
}

func TestURLTimeoutWins(t *testing.T) {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL not set")
	}
	sep := "?"
	if strings.Contains(url, "?") {
		sep = "&"
	}
	st := openWith(t, url+sep+"statement_timeout=7000", DefaultOptions())
	if got := show(t, st, "statement_timeout"); got != "7s" {
		t.Fatalf("statement_timeout = %q, want the URL's 7s", got)
	}
	if got := show(t, st, "lock_timeout"); got != "2s" {
		t.Fatalf("lock_timeout = %q, want 2s", got)
	}
}

func TestDBErrorKind(t *testing.T) {
	for err, want := range map[error]string{
		context.Canceled:         "canceled",
		context.DeadlineExceeded: "timeout",
		os.ErrClosed:             "connection",
	} {
		if got := dbErrorKind(err); got != want {
			t.Errorf("%v: %q, want %q", err, got, want)
		}
	}
}
