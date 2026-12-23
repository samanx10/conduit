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

	q, err := st.EnqueueDocument(ctx, tenant, "Expense policy", "/tmp/x/"+tenant+".md", "text/markdown", 10, Quota{})
	if err != nil {
		t.Fatal(err)
	}
	if q.DocumentID == "" || q.JobID == 0 || q.Status != "pending" || q.JobStatus != "queued" {
		t.Fatalf("queued %+v", q)
	}

	docs, err := st.Documents(ctx, tenant, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 || docs[0].JobStatus == nil || *docs[0].JobStatus != "queued" {
		t.Fatalf("documents %+v", docs)
	}
	if docs, _ := st.Documents(ctx, other, nil, 10); len(docs) != 0 {
		t.Fatal("another tenant sees the upload")
	}

	// A failed job's reason reaches the listing.
	if _, err := pool.Exec(ctx, `UPDATE ingest_jobs SET status = 'failed', last_error = 'pdf is password protected' WHERE id = $1`, q.JobID); err != nil {
		t.Fatal(err)
	}
	docs, _ = st.Documents(ctx, tenant, nil, 10)
	if docs[0].JobError == nil || *docs[0].JobError != "pdf is password protected" {
		t.Fatalf("job error missing: %+v", docs[0])
	}

	// First upload for a tenant that has no row yet creates it.
	fresh := tenant + "_new"
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM tenants WHERE id = $1`, fresh) })
	if _, err := st.EnqueueDocument(ctx, fresh, "Doc", "/tmp/x/"+fresh+".md", "text/markdown", 10, Quota{}); err != nil {
		t.Fatalf("new tenant: %v", err)
	}
	if _, err := st.EnqueueDocument(ctx, "", "Doc", "/tmp/y.md", "text/markdown", 10, Quota{}); err == nil {
		t.Fatal("no tenant must fail")
	}

	// A group-restricted document is listed only for members of the group.
	if _, err := pool.Exec(ctx, `UPDATE documents SET acl = '{hr}' WHERE id = $1`, q.DocumentID); err != nil {
		t.Fatal(err)
	}
	if docs, _ := st.Documents(ctx, tenant, nil, 10); len(docs) != 0 {
		t.Fatal("restricted document listed for a caller in no group")
	}
	if docs, _ := st.Documents(ctx, tenant, []string{"finance"}, 10); len(docs) != 0 {
		t.Fatal("restricted document listed for a caller in another group")
	}
	if docs, _ := st.Documents(ctx, tenant, []string{"hr"}, 10); len(docs) != 1 {
		t.Fatal("restricted document hidden from a group member")
	}
}
