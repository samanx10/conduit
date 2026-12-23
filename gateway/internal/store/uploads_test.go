package store

import (
	"context"
	"testing"

	"github.com/samanx10/conduit/gateway/internal/testdb"
)

func TestEnqueueDocument(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	st := &Store{pool: pool}
	tenant := testdb.Tenant(t, pool, "upload_test")
	other := testdb.Tenant(t, pool, "upload_other")

	q, err := st.EnqueueDocument(ctx, Upload{Tenant: tenant, Title: "Expense policy", SourceURI: "/tmp/x/" + tenant + ".md", Mime: "text/markdown", Size: 10}, Quota{})
	if err != nil {
		t.Fatal(err)
	}
	if q.DocumentID == "" || q.JobID == 0 || q.Status != "pending" || q.JobStatus != "queued" {
		t.Fatalf("queued %+v", q)
	}

	docs := docList(t, st, tenant, nil)
	if len(docs) != 1 || docs[0].JobStatus == nil || *docs[0].JobStatus != "queued" {
		t.Fatalf("documents %+v", docs)
	}
	if docs := docList(t, st, other, nil); len(docs) != 0 {
		t.Fatal("another tenant sees the upload")
	}

	// A failed job's reason reaches the listing.
	if _, err := pool.Exec(ctx, `UPDATE ingest_jobs SET status = 'failed', last_error = 'pdf is password protected' WHERE id = $1`, q.JobID); err != nil {
		t.Fatal(err)
	}
	docs = docList(t, st, tenant, nil)
	if docs[0].JobError == nil || *docs[0].JobError != "pdf is password protected" {
		t.Fatalf("job error missing: %+v", docs[0])
	}

	// First upload for a tenant that has no row yet creates it.
	fresh := tenant + "_new"
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM tenants WHERE id = $1`, fresh) })
	if _, err := st.EnqueueDocument(ctx, Upload{Tenant: fresh, Title: "Doc", SourceURI: "/tmp/x/" + fresh + ".md", Mime: "text/markdown", Size: 10}, Quota{}); err != nil {
		t.Fatalf("new tenant: %v", err)
	}
	if _, err := st.EnqueueDocument(ctx, Upload{Tenant: "", Title: "Doc", SourceURI: "/tmp/y.md", Mime: "text/markdown", Size: 10}, Quota{}); err == nil {
		t.Fatal("no tenant must fail")
	}

	// A group-restricted document is listed only for members of the group.
	if _, err := pool.Exec(ctx, `UPDATE documents SET acl = '{hr}' WHERE id = $1`, q.DocumentID); err != nil {
		t.Fatal(err)
	}
	if docs := docList(t, st, tenant, nil); len(docs) != 0 {
		t.Fatal("restricted document listed for a caller in no group")
	}
	if docs := docList(t, st, tenant, []string{"finance"}); len(docs) != 0 {
		t.Fatal("restricted document listed for a caller in another group")
	}
	if docs := docList(t, st, tenant, []string{"hr"}); len(docs) != 1 {
		t.Fatal("restricted document hidden from a group member")
	}
}

func docList(t *testing.T, st *Store, tenant string, groups []string) []Document {
	t.Helper()
	page, err := st.Documents(context.Background(), tenant, groups, DocumentQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	return page.Documents
}
