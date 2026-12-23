package store

import (
	"context"
	"testing"

	"github.com/samanx10/conduit/gateway/internal/testdb"
)

// Sample documents count toward the document and storage caps but are not
// uploads: the hourly upload figure leaves them out (QA 2026-12-24: Settings
// said 12 uploads right after a sample load while Documents said 30 of 30 left).
func TestWorkspaceUsageLeavesSampleLoadsOutOfUploads(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	st := &Store{pool: pool}
	tenant := testdb.Tenant(t, pool, "usage_test")

	for _, uri := range []string{"sample://acme/billing-policy.md", "sample://acme/runbook-vpn.md", "/tmp/uploads/" + tenant + "/notes.md"} {
		if _, err := pool.Exec(ctx, `INSERT INTO documents (tenant_id, title, source_uri, mime, size_bytes) VALUES ($1, 'Doc', $2, 'text/markdown', 100)`, tenant, uri); err != nil {
			t.Fatal(err)
		}
	}
	// An upload from two hours ago is outside the window.
	if _, err := pool.Exec(ctx, `INSERT INTO documents (tenant_id, title, source_uri, mime, size_bytes, created_at) VALUES ($1, 'Old', $2, 'text/markdown', 50, now() - interval '2 hours')`, tenant, "/tmp/uploads/"+tenant+"/old.md"); err != nil {
		t.Fatal(err)
	}

	u, err := st.WorkspaceUsage(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	if u.Documents != 4 || u.Bytes != 350 {
		t.Fatalf("caps must count every document: %+v", u)
	}
	if u.UploadsLastHour != 1 {
		t.Fatalf("uploads in the last hour = %d, want 1 (sample loads and older uploads left out)", u.UploadsLastHour)
	}
}
