package server_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/samanx10/conduit/gateway/internal/audit"
	"github.com/samanx10/conduit/gateway/internal/notify"
	"github.com/samanx10/conduit/gateway/internal/secrets"
	"github.com/samanx10/conduit/gateway/internal/server"
	"github.com/samanx10/conduit/gateway/internal/testmcp"
)

func TestSlackAndWebShareApprovalRules(t *testing.T) {
	e := upstreamEnv(t)
	ctx := context.Background()
	var updates, held atomic.Int32
	var heldBlocks atomic.Value
	slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/oauth.v2.access":
			_, _ = io.WriteString(w, `{"ok":true,"access_token":"fake-bot","team":{"id":"T41","name":"Engineering"},"incoming_webhook":{"channel_id":"C41","channel":"#approvals"}}`)
		case "/chat.postMessage":
			body, _ := io.ReadAll(r.Body)
			heldBlocks.Store(string(body))
			n := held.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "channel": "C41", "ts": string(rune('0'+n)) + ".1"})
		case "/chat.update":
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "conduit_approve") || strings.Contains(string(body), "conduit_reject") {
				t.Error("decision buttons survived a terminal update")
			}
			updates.Add(1)
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer slack.Close()
	box, _ := secrets.FromEnv("", true)
	svc := notify.New(e.st.Pool(), box, notify.Config{WebURL: "https://conduit.example", AllowPrivate: true, Slack: notify.SlackConfig{
		ClientID: "client", ClientSecret: "secret", SigningSecret: "test", APIURL: slack.URL,
	}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.api.SetOversight(&server.Oversight{Notify: svc, Policies: e.policies})
	e.approvals.SetNotifier(svc)
	admin := e.tokenWith(e.tenantA, "creator", map[string]any{"role": "admin", "admins": 2})
	start := func(method, path string, b any) map[string]any {
		t.Helper()
		status, out := e.do(method, path, admin, b)
		if status >= 300 {
			t.Fatalf("%s %s: %d %v", method, path, status, out)
		}
		return out
	}
	browser := strings.Repeat("b", 43)
	link := start("POST", "/v1/slack/install", map[string]string{"browser": browser})
	authURL, _ := url.Parse(link["url"].(string))
	start("POST", "/v1/slack/install/complete", map[string]string{"browser": browser, "state": authURL.Query().Get("state"), "code": "code"})
	mcp := testmcp.New(t, testmcp.Def("change", "Updates a record.", false))
	e.addServer(e.tenantA, mcp)
	created := start("POST", "/v1/agents", map[string]string{"name": "Slack test agent"})
	a := created["agent"].(map[string]any)
	agent := agentCreds{id: a["id"].(string), clientID: a["client_id"].(string), secret: created["client_secret"].(string), tenant: e.tenantA}
	start("POST", "/v1/grants", map[string]string{"agent_id": agent.id, "tool": "gh__change"})
	cs := e.session(e.agentToken(agent))
	code, body := callTool(t, cs, "gh__change", map[string]any{"q": "<!channel> & <@U123>"}, "")
	if code != "PENDING_APPROVAL" {
		t.Fatalf("hold: %s %v", code, body)
	}
	id := body["call_id"].(string)
	if _, err := svc.DispatchDue(ctx); err != nil {
		t.Fatal(err)
	}
	if held.Load() != 1 || !strings.Contains(heldBlocks.Load().(string), "conduit_approve") {
		t.Fatalf("held message: %v", heldBlocks.Load())
	}
	call, err := e.approvals.Get(ctx, e.tenantA, id)
	if err != nil {
		t.Fatal(err)
	}
	d := notify.SlackDecision{Tenant: e.tenantA, User: "creator", CallID: id, Approve: true,
		AdminCount: 2, Hash: notify.ApprovalArgsHash(call.Args, audit.Redact(call.Args))}
	if msg, err := e.api.DecideSlack(ctx, d); err != nil || !strings.Contains(msg, "Another workspace admin") {
		t.Fatalf("self-approval: %s %v", msg, err)
	}
	d.User = "slack-approver"
	bad := d
	bad.Hash = "wrong"
	if msg, err := e.api.DecideSlack(ctx, bad); err != nil || !strings.Contains(msg, "full arguments") {
		t.Fatalf("bad digest: %s %v", msg, err)
	}

	var wg sync.WaitGroup
	webApprover := e.tokenWith(e.tenantA, "web-approver", map[string]any{"role": "admin", "admins": 2})
	wg.Go(func() {
		status, _ := e.do("POST", "/v1/approvals/"+id+"/approve", webApprover, nil)
		if status != 200 && status != 409 {
			t.Errorf("web decision status: %d", status)
		}
	})
	wg.Go(func() {
		msg, err := e.api.DecideSlack(ctx, d)
		if err != nil || !strings.Contains(msg, "approved") {
			t.Errorf("Slack decision: %s %v", msg, err)
		}
	})
	wg.Wait()
	if _, err := svc.DispatchDue(ctx); err != nil {
		t.Fatal(err)
	}
	if len(mcp.Calls()) != 1 || updates.Load() != 1 {
		t.Fatalf("tool calls %d, Slack updates %d", len(mcp.Calls()), updates.Load())
	}
}
