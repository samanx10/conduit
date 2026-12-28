package notify_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samanx10/conduit/gateway/internal/notify"
	"github.com/samanx10/conduit/gateway/internal/secrets"
	"github.com/samanx10/conduit/gateway/internal/testdb"
)

func TestSlackInboxAndLink(t *testing.T) {
	var oauthCalls, replies atomic.Int32
	var private, modal atomic.Value
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/oauth.v2.access":
			oauthCalls.Add(1)
			_, _ = io.WriteString(w, `{"ok":true,"access_token":"fake-bot","team":{"id":"T42","name":"Engineering"},"incoming_webhook":{"channel_id":"C42","channel":"#approvals"}}`)
		case "/views.open":
			var body struct {
				Trigger string `json:"trigger_id"`
				View    struct {
					Metadata string `json:"private_metadata"`
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Trigger != "trigger" || body.View.Metadata == "" {
				t.Error("invalid rejection modal")
			}
			modal.Store(body.View.Metadata)
			_, _ = io.WriteString(w, `{"ok":true}`)
		case "/actions/reply":
			body, _ := io.ReadAll(r.Body)
			private.Store(string(body))
			replies.Add(1)
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			t.Errorf("unexpected Slack API path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer fake.Close()
	cfg := notify.Config{WebURL: "https://conduit.example", AllowPrivate: true, Slack: notify.SlackConfig{
		APIURL: fake.URL, ClientID: "fake-client", ClientSecret: "fake-secret", SigningSecret: "sign-request",
	}}
	f := setup(t, cfg)
	ctx := context.Background()
	box, _ := secrets.FromEnv("", true)
	svc := notify.New(testdb.Login(t, f.pool, "conduit_gateway"), box, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	browser := strings.Repeat("A", 43)
	link, err := svc.StartSlack(ctx, f.tenant, by.ID, browser)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(link)
	if u.Query().Get("redirect_uri") != "https://conduit.example/oauth/slack/callback" {
		t.Fatal(link)
	}
	state := u.Query().Get("state")
	if err := svc.FinishSlack(ctx, f.tenant, state, "fake-code", "other-browser", by); err == nil {
		t.Fatal("wrong browser accepted")
	}
	if err := svc.FinishSlack(ctx, f.tenant, state, "fake-code", browser, by); err != nil {
		t.Fatal(err)
	}
	if err := svc.FinishSlack(ctx, f.tenant, state, "fake-code", browser, by); err == nil || oauthCalls.Load() != 1 {
		t.Fatal("Slack OAuth state replayed")
	}
	c := heldCall()
	_, err = f.pool.Exec(ctx, `INSERT INTO slack_messages (team_id,slack_channel,ts,tenant_id,channel_id,call_id,args_hash)
		SELECT 'T42','C42','1.2',tenant_id,id,$2::uuid,'hash' FROM notification_channels WHERE tenant_id=$1 AND kind='slack_app'`, f.tenant, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(map[string]any{
		"type": "block_actions", "team": map[string]string{"id": "T42"}, "user": map[string]string{"id": "U42"},
		"channel": map[string]string{"id": "C42"}, "message": map[string]string{"ts": "1.2"}, "response_url": fake.URL + "/actions/reply",
		"actions": []any{map[string]string{"action_id": "conduit_approve", "action_ts": "1.3", "value": fmt.Sprintf(`{"call_id":%q,"args_hash":"hash"}`, c.ID)}},
	})
	body := url.Values{"payload": {string(payload)}}.Encode()
	click := func(body, signed string, stamp time.Time) int {
		ts := fmt.Sprint(stamp.Unix())
		mac := hmac.New(sha256.New, []byte("sign-request"))
		_, _ = io.WriteString(mac, "v0:"+ts+":"+signed)
		req := httptest.NewRequest(http.MethodPost, "/v1/slack/actions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Slack-Request-Timestamp", ts)
		req.Header.Set("X-Slack-Signature", "v0="+hex.EncodeToString(mac.Sum(nil)))
		w := httptest.NewRecorder()
		svc.SlackActions(w, req)
		return w.Code
	}
	for _, status := range []int{
		click(body, "invalid-signature", time.Now()), click(body, body, time.Now().Add(-6*time.Minute)), click(body+"&x=1", body, time.Now()),
	} {
		if status != 401 {
			t.Fatalf("invalid request status %d", status)
		}
	}
	for range 5 {
		if status := click(body, body, time.Now()); status != 200 {
			t.Fatalf("Slack click: %d", status)
		}
	}
	var count int
	if err = f.pool.QueryRow(ctx, `SELECT count(*) FROM slack_actions WHERE tenant_id=$1`, f.tenant).Scan(&count); err != nil || count != 1 {
		t.Fatalf("durable inbox rows %d: %v", count, err)
	}
	decide := func(context.Context, notify.SlackDecision) (string, error) {
		t.Error("unlinked user reached the approval service")
		return "", nil
	}
	// A fresh service owns no in-memory state from acknowledgement.
	worker := notify.New(testdb.Login(t, f.pool, "conduit_gateway"), box, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if done, err := worker.ProcessSlackAction(ctx, decide); err != nil || !done || replies.Load() != 1 {
		t.Fatalf("durable work: %v %v; replies %d", done, err, replies.Load())
	}
	var reply struct{ Text string }
	if err := json.Unmarshal([]byte(private.Load().(string)), &reply); err != nil {
		t.Fatal(err)
	}
	_, code, _ := strings.Cut(reply.Text, "?code=")
	if code == "" {
		t.Fatal(reply.Text)
	}
	if got, err := svc.SlackLink(ctx, f.tenant, code); err != nil || got.Team != "Engineering" || got.User != "U42" {
		t.Fatalf("identity: %+v %v", got, err)
	}
	if err := svc.ConfirmSlackLink(ctx, "other-workspace", by.ID, code); err == nil {
		t.Fatal("cross-tenant link")
	}
	if err := svc.ConfirmSlackLink(ctx, f.tenant, by.ID, code); err != nil {
		t.Fatal(err)
	}
	if err := svc.ConfirmSlackLink(ctx, f.tenant, by.ID, code); err == nil {
		t.Fatal("replayed link")
	}
	if done, err := worker.ProcessSlackAction(ctx, decide); err != nil || done {
		t.Fatalf("duplicate action: %v %v", done, err)
	}
	reject := strings.ReplaceAll(string(payload), "conduit_approve", "conduit_reject")
	reject = strings.Replace(reject, `"type":"block_actions"`, `"type":"block_actions","trigger_id":"trigger"`, 1)
	rejectForm := url.Values{"payload": {reject}}.Encode()
	if status := click(rejectForm, rejectForm, time.Now()); status != 200 {
		t.Fatalf("reject click: %d", status)
	}
	meta, ok := modal.Load().(string)
	if !ok || meta == "" {
		t.Fatal("reject modal did not open")
	}
	view := fmt.Sprintf(`{"type":"view_submission","team":{"id":"T42"},"user":{"id":"U42"},"view":
		{"id":"V42","callback_id":"conduit_reject","private_metadata":%q,
		"state":{"values":{"reason":{"reason":{"value":"Wrong target"}}}}}}`, meta)
	viewForm := url.Values{"payload": {view}}.Encode()
	if status := click(viewForm, viewForm, time.Now()); status != 200 {
		t.Fatalf("reject submit: %d", status)
	}
	var reason string
	if err = f.pool.QueryRow(ctx, `SELECT reason FROM slack_actions WHERE tenant_id=$1 AND NOT approve`, f.tenant).Scan(&reason); err != nil || reason != "Wrong target" {
		t.Fatalf("stored rejection %q: %v", reason, err)
	}
	if done, err := worker.ProcessSlackAction(ctx, decide); err != nil || !done || !strings.Contains(private.Load().(string), "current workspace admin") {
		t.Fatalf("linked user without current role: %v %v", done, err)
	}

}

func TestSlackApprovalRequiresFullArguments(t *testing.T) {
	if got := notify.ApprovalArgsHash(json.RawMessage(`{"b":"two","a":"one"}`), json.RawMessage(`{"a":"one","b":"two"}`)); got == "" {
		t.Fatal("canonical argument order changed the decision")
	}
	if got := notify.ApprovalArgsHash(json.RawMessage(`{"password":"secret"}`), json.RawMessage(`{"password":"[REDACTED]"}`)); got != "" {
		t.Fatal("redacted arguments got an approval button")
	}
	long := json.RawMessage(`{"text":"` + strings.Repeat("x", 2501) + `"}`)
	if notify.ApprovalArgsHash(long, long) != "" {
		t.Fatal("long arguments got an approval button")
	}
}
