package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/testdb"
)

// Concurrent uploads for one tenant take turns on the tenant row: with room
// for exactly one more document, exactly one of eight parallel uploads lands.
func TestQuotaHoldsUnderConcurrentUploads(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	st := &Store{pool: pool}
	tenant := testdb.Tenant(t, pool, "quota_race")

	quota := Quota{MaxDocuments: 3, MaxBytes: 1 << 20}
	for i := range 2 {
		if _, err := st.EnqueueDocument(ctx, Upload{Tenant: tenant, Title: "Doc", SourceURI: fmt.Sprintf("/tmp/q/%s/%d.md", tenant, i), Mime: "text/markdown", Size: 100}, quota); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, over := 0, 0
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := st.EnqueueDocument(ctx, Upload{Tenant: tenant, Title: "Doc", SourceURI: fmt.Sprintf("/tmp/q/%s/r%d.md", tenant, i), Mime: "text/markdown", Size: 100}, quota)
			mu.Lock()
			defer mu.Unlock()
			var q ErrQuota
			switch {
			case err == nil:
				ok++
			case errors.As(err, &q):
				over++
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if ok != 1 || over != 7 {
		t.Fatalf("%d uploads landed and %d were over quota, want 1 and 7", ok, over)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM documents WHERE tenant_id = $1`, tenant).Scan(&n)
	if n != 3 {
		t.Fatalf("%d documents stored, the cap is 3", n)
	}
}

func TestByteQuotaAndDeleteFreesIt(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	st := &Store{pool: pool}
	tenant := testdb.Tenant(t, pool, "quota_bytes")
	quota := Quota{MaxDocuments: 100, MaxBytes: 1000}

	first, err := st.EnqueueDocument(ctx, Upload{Tenant: tenant, Title: "Big", SourceURI: "/tmp/qb/" + tenant + "/1.md", Mime: "text/markdown", Size: 900}, quota)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.EnqueueDocument(ctx, Upload{Tenant: tenant, Title: "Too much", SourceURI: "/tmp/qb/" + tenant + "/2.md", Mime: "text/markdown", Size: 200}, quota)
	var q ErrQuota
	if !errors.As(err, &q) {
		t.Fatalf("over the byte cap: got %v", err)
	}
	if _, err := st.DeleteDocument(ctx, tenant, nil, first.DocumentID, adminlog.Actor{ID: "user_1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnqueueDocument(ctx, Upload{Tenant: tenant, Title: "Fits now", SourceURI: "/tmp/qb/" + tenant + "/3.md", Mime: "text/markdown", Size: 200}, quota); err != nil {
		t.Fatalf("deleting a document must free its bytes: %v", err)
	}
}

func TestDeleteDocument(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	st := &Store{pool: pool}
	tenant := testdb.Tenant(t, pool, "delete_doc")
	other := testdb.Tenant(t, pool, "delete_other")

	q, err := st.EnqueueDocument(ctx, Upload{Tenant: tenant, Title: "Runbook", SourceURI: "/tmp/d/" + tenant + ".md", Mime: "text/markdown", Size: 42}, Quota{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO chunks (tenant_id, document_id, ord, text, embedding)
		SELECT $1, $2, g, 'chunk ' || g, array_fill(0.1, ARRAY[768])::vector FROM generate_series(0, 2) g`,
		tenant, q.DocumentID); err != nil {
		t.Fatal(err)
	}

	// Another tenant, a malformed id and an unknown id all read as not found.
	for name, call := range map[string]func() error{
		"other tenant": func() error {
			_, err := st.DeleteDocument(ctx, other, nil, q.DocumentID, adminlog.Actor{ID: "user_2"})
			return err
		},
		"not a uuid": func() error {
			_, err := st.DeleteDocument(ctx, tenant, nil, "1 OR 1=1", adminlog.Actor{ID: "user_1"})
			return err
		},
		"unknown": func() error {
			_, err := st.DeleteDocument(ctx, tenant, nil, "00000000-0000-0000-0000-000000000000", adminlog.Actor{ID: "user_1"})
			return err
		},
	} {
		if err := call(); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s: got %v, want ErrNotFound", name, err)
		}
	}
	// A group-restricted document is not deletable by someone outside the group.
	if _, err := pool.Exec(ctx, `UPDATE documents SET acl = '{hr}' WHERE id = $1`, q.DocumentID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DeleteDocument(ctx, tenant, []string{"finance"}, q.DocumentID, adminlog.Actor{ID: "user_1"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("restricted document deleted by a non-member: %v", err)
	}

	del, err := st.DeleteDocument(ctx, tenant, []string{"hr"}, q.DocumentID, adminlog.Actor{ID: "user_1"})
	if err != nil {
		t.Fatal(err)
	}
	if del.Chunks != 3 || del.Title != "Runbook" || del.StorageDeletion == 0 {
		t.Fatalf("deleted %+v", del)
	}
	// The refused deletes above wrote nothing; this one wrote one admin event.
	events, err := adminlog.Recent(ctx, pool, tenant, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Action != adminlog.DocumentDelete || events[0].TargetID != q.DocumentID ||
		events[0].Actor != "user_1" || events[0].Detail["chunks"] != 3.0 || events[0].Detail["title"] != nil {
		t.Fatalf("admin events %+v", events)
	}
	var docs, chunks, jobs int
	_ = pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM documents WHERE id = $1),
		(SELECT count(*) FROM chunks WHERE document_id = $1),
		(SELECT count(*) FROM ingest_jobs WHERE document_id = $1)`, q.DocumentID).Scan(&docs, &chunks, &jobs)
	if docs+chunks+jobs != 0 {
		t.Fatalf("left behind: %d documents, %d chunks, %d jobs", docs, chunks, jobs)
	}

	// The trace: who, what, when; and it can't be rewritten.
	var actor, title string
	var n, size int64
	if err := pool.QueryRow(ctx, `SELECT actor, title, chunks, size_bytes FROM document_deletions WHERE document_id = $1`,
		q.DocumentID).Scan(&actor, &title, &n, &size); err != nil {
		t.Fatal(err)
	}
	if actor != "user_1" || title != "Runbook" || n != 3 || size != 42 {
		t.Fatalf("trace %s %s %d %d", actor, title, n, size)
	}
	if _, err := pool.Exec(ctx, `UPDATE document_deletions SET actor = 'someone else' WHERE document_id = $1`, q.DocumentID); err == nil {
		t.Fatal("the deletion trace must be append-only")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM document_deletions WHERE document_id = $1`, q.DocumentID); err == nil {
		t.Fatal("the deletion trace must be append-only")
	}

	// Deleting it again is not found, and writes no second trace.
	if _, err := st.DeleteDocument(ctx, tenant, []string{"hr"}, q.DocumentID, adminlog.Actor{ID: "user_1"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}

	// The outbox row is leased to the request for a while, then due.
	due, err := st.DueStorageDeletions(ctx, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range due {
		if d.ID == del.StorageDeletion {
			t.Fatal("a fresh outbox row is the deleting request's to try first")
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE storage_deletions SET not_before = now() - interval '1 second' WHERE id = $1`, del.StorageDeletion); err != nil {
		t.Fatal(err)
	}
	if err := st.RetryStorageDeletion(ctx, del.StorageDeletion, "storage down"); err != nil {
		t.Fatal(err)
	}
	var attempts int
	var wait float64
	_ = pool.QueryRow(ctx, `SELECT attempts, extract(epoch FROM not_before - now()) FROM storage_deletions WHERE id = $1`,
		del.StorageDeletion).Scan(&attempts, &wait)
	if attempts != 1 || wait < 25 || wait > 35 {
		t.Fatalf("after one failure: attempts %d, next try in %.0fs, want 1 and about 30s", attempts, wait)
	}
	if err := st.FinishStorageDeletion(ctx, del.StorageDeletion); err != nil {
		t.Fatal(err)
	}
}

// The race the tenant lock closes, made deterministic: another upload's
// transaction holds the lock and has inserted the last allowed document but
// not committed. A second upload must wait for it, then see the quota full.
// Without the lock it would count the committed rows only and get in too.
func TestQuotaWaitsForAnUploadInFlight(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	st := &Store{pool: pool}
	tenant := testdb.Tenant(t, pool, "quota_wait")
	quota := Quota{MaxDocuments: 1}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT 1 FROM tenants WHERE id = $1 FOR UPDATE`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO documents (tenant_id, title, source_uri, mime) VALUES ($1, 'First', '/tmp/w/1.md', 'text/markdown')`, tenant); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := st.EnqueueDocument(ctx, Upload{Tenant: tenant, Title: "Second", SourceURI: "/tmp/w/2.md", Mime: "text/markdown", Size: 1}, quota)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the second upload did not wait for the first: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var q ErrQuota
	if err := <-done; !errors.As(err, &q) {
		t.Fatalf("after the first commit the quota is full; got %v", err)
	}
}
