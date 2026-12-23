package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/testdb"
)

// An ACL change that lands while the worker is mid-ingest must not miss the
// chunks the worker is about to commit with the old list. The worker's
// fenced write holds its job's row lock until it commits; SetDocumentACL
// locks the jobs first, so it waits, then rewrites those chunks too.
func TestSetDocumentACLWaitsForAnIngestInFlight(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	st := &Store{pool: pool}
	tenant := testdb.Tenant(t, pool, "acl_race")
	q, err := st.EnqueueDocument(ctx, Upload{Tenant: tenant, Title: "Plan", SourceURI: "/tmp/acl/" + tenant + ".md", Mime: "text/markdown", Size: 1}, Quota{})
	if err != nil {
		t.Fatal(err)
	}

	// The worker: fence (lock the job row), write a chunk with the
	// document's current (empty) ACL, and hold the transaction open.
	done := make(chan error, 1)
	worker2, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer worker2.Rollback(ctx) //nolint:errcheck
	if _, err := worker2.Exec(ctx, `UPDATE ingest_jobs SET updated_at = now() WHERE id = $1`, q.JobID); err != nil {
		t.Fatal(err)
	}
	if _, err := worker2.Exec(ctx, `
		INSERT INTO chunks (tenant_id, document_id, ord, text, acl, embedding)
		VALUES ($1, $2, 1, 'more', (SELECT acl FROM documents WHERE id = $2), array_fill(0.01::real, ARRAY[768])::vector)`,
		tenant, q.DocumentID); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, err := st.SetDocumentACL(ctx, tenant, []string{"hr"}, q.DocumentID, []string{"hr"}, adminlog.Actor{ID: "user_hr"})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("did not wait (%v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := worker2.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var open int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM chunks WHERE document_id = $1 AND acl <> '{hr}'`, q.DocumentID).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if open != 0 {
		t.Fatalf("%d chunks committed by the worker kept the old, open ACL", open)
	}
}

func TestCleanACL(t *testing.T) {
	got, err := CleanACL([]string{" it", "hr", "", "it"})
	if err != nil || len(got) != 2 || got[0] != "hr" || got[1] != "it" {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range [][]string{{"HR"}, {"a b"}, {"-x"}, {"x/y"}, {string(make([]byte, 64))}} {
		if _, err := CleanACL(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	many := make([]string, 21)
	for i := range many {
		many[i] = "t" + string(rune('a'+i))
	}
	if _, err := CleanACL(many); err == nil {
		t.Fatal("21 teams accepted")
	}
	// A workspace's team list (the sample load's) may be longer than one ACL.
	if got, err := CleanTeams(many); err != nil || len(got) != 21 {
		t.Fatalf("21 workspace teams: %v %v", got, err)
	}
	if _, err := CleanTeams(append(many, "HR")); err == nil {
		t.Fatal("a bad slug in the team list accepted")
	}
	lots := make([]string, MaxWorkspaceTeams+1)
	for i := range lots {
		lots[i] = fmt.Sprintf("team-%d", i)
	}
	if _, err := CleanTeams(lots); err == nil {
		t.Fatalf("%d teams accepted", len(lots))
	}
	if err := CheckReachable([]string{"hr"}, []string{"it"}); !errors.Is(err, ErrSelfLockout) {
		t.Fatal("lockout not caught")
	}
	if CheckReachable(nil, nil) != nil || CheckReachable([]string{"hr", "it"}, []string{"it"}) != nil {
		t.Fatal("reachable lists refused")
	}
}

func TestEnqueueDuplicateIsCheckedBeforeTheQuota(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	st := &Store{pool: pool}
	tenant := testdb.Tenant(t, pool, "dup_quota")
	sha := "aa00000000000000000000000000000000000000000000000000000000000000"
	quota := Quota{MaxDocuments: 1}
	first, err := st.EnqueueDocument(ctx, Upload{Tenant: tenant, Title: "One", SourceURI: "/tmp/dq/1", Mime: "text/plain", Size: 1, SHA256: sha}, quota)
	if err != nil {
		t.Fatal(err)
	}
	// Full workspace, same bytes: the answer is "you have it", not "you're full".
	_, err = st.EnqueueDocument(ctx, Upload{Tenant: tenant, Title: "Copy", SourceURI: "/tmp/dq/2", Mime: "text/plain", Size: 1, SHA256: sha}, quota)
	var dup ErrDuplicate
	if !errors.As(err, &dup) || dup.ID != first.DocumentID || dup.Title != "One" {
		t.Fatalf("want ErrDuplicate of the first, got %v", err)
	}
	_, err = st.EnqueueDocument(ctx, Upload{Tenant: tenant, Title: "Other", SourceURI: "/tmp/dq/3", Mime: "text/plain", Size: 1,
		SHA256: "bb00000000000000000000000000000000000000000000000000000000000000"}, quota)
	var over ErrQuota
	if !errors.As(err, &over) {
		t.Fatalf("different bytes over quota: %v", err)
	}
}
