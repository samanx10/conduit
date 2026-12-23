package server_test

import (
	"context"
	"testing"
)

// The admin change log is open to every member and the demo sign-in, so it
// never shows a document's title: not for new events, and not for events
// written before titles were left out.
func TestAdminLogHidesDocumentTitles(t *testing.T) {
	e := newEnv(t, generous)
	ctx := context.Background()
	if _, err := e.st.Pool().Exec(ctx, `
		INSERT INTO admin_events (tenant_id, actor, action, target_type, target_id, detail)
		VALUES ($1, 'user_1', 'document.delete', 'document', gen_random_uuid()::text, '{"title": "Compensation bands 2027", "chunks": 4}'),
		       ($1, 'user_1', 'agent.create', 'agent', gen_random_uuid()::text, '{"name": "it-bot"}')`, e.tenantA); err != nil {
		t.Fatal(err)
	}
	status, body := e.do("GET", "/v1/audit/admin", e.roleToken(e.tenantA, "demo"), nil)
	if status != 200 {
		t.Fatalf("admin log as demo: %d %v", status, body)
	}
	seen := map[string]map[string]any{}
	for _, raw := range body["events"].([]any) {
		ev := raw.(map[string]any)
		seen[ev["action"].(string)] = ev["detail"].(map[string]any)
	}
	if d := seen["document.delete"]; d == nil || d["title"] != nil || d["chunks"] != 4.0 {
		t.Fatalf("document.delete detail: %v", d)
	}
	if d := seen["agent.create"]; d == nil || d["name"] != "it-bot" {
		t.Fatalf("other events keep their detail: %v", d)
	}
}
