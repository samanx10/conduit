package notify_test

// Against real Postgres (DATABASE_URL) and local HTTP receivers; no request
// leaves the machine. Skipped without DATABASE_URL.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/notify"
	"github.com/samanx10/conduit/gateway/internal/secrets"
	"github.com/samanx10/conduit/gateway/internal/testdb"
)

var by = adminlog.Actor{ID: "user_admin", Name: "Ada"}

type fx struct {
	pool   *pgxpool.Pool
	tenant string
	svc    *notify.Service
	logs   *bytes.Buffer
}

func setup(t *testing.T, cfg notify.Config) fx {
	t.Helper()
	pool := testdb.Open(t)
	tenant := testdb.Tenant(t, pool, "notify")
	box, err := secrets.FromEnv("", true)
	if err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	log := slog.New(slog.NewTextHandler(&syncWriter{w: logs}, nil))
	if cfg.WebURL == "" {
		cfg.WebURL = "https://conduit.example"
	}
	return fx{pool: pool, tenant: tenant, svc: notify.New(pool, box, cfg, log), logs: logs}
}

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func (f fx) enqueue(t *testing.T, event string, c notify.Call) {
	t.Helper()
	ctx := context.Background()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	c.Tenant = f.tenant
	if err := f.svc.Enqueue(ctx, tx, event, c); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func heldCall() notify.Call {
	return notify.Call{ID: "6f1c2a7e-1111-4222-8333-944455556666", AgentID: "a1a1a1a1-0000-0000-0000-000000000000",
		AgentName: "it-bot", Tool: "reset_password", Status: "pending",
		Args:        json.RawMessage(`{"email":"dana.lee@acme.example","reason":"locked out"}`),
		RequestedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour), TraceURL: "https://tracebase.example/runs/r1",
		Caller: json.RawMessage(`{"product":"tracebase","agent":"it-triage"}`)}
}

// Make every queued row due now (the retry waits are minutes long).
func (f fx) dueNow(t *testing.T) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `UPDATE notification_outbox SET next_attempt_at = now() - interval '1 s'
		WHERE tenant_id = $1 AND delivered_at IS NULL AND failed_at IS NULL`, f.tenant); err != nil {
		t.Fatal(err)
	}
}

func (f fx) deliveries(t *testing.T, channel string) []notify.Delivery {
	t.Helper()
	ds, err := f.svc.Deliveries(context.Background(), f.tenant, channel, 50)
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

func TestBackoffDoublesToAnHour(t *testing.T) {
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute,
		16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour}
	for i, w := range want {
		if got := notify.Backoff(i + 1); got != w {
			t.Errorf("Backoff(%d) = %s, want %s", i+1, got, w)
		}
	}
}

func TestSignAndVerify(t *testing.T) {
	body := []byte(`{"type":"call.held"}`)
	now := time.Unix(1_800_000_000, 0)
	sig := notify.Sign("whsec_x", now.Unix(), body)
	if !strings.HasPrefix(sig, "t=1800000000,v1=") {
		t.Fatalf("signature %q", sig)
	}
	if err := notify.Verify("whsec_x", sig, body, 5*time.Minute, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"wrong secret": notify.Verify("whsec_y", sig, body, 5*time.Minute, now),
		"changed body": notify.Verify("whsec_x", sig, []byte(`{"type":"call.decided"}`), 5*time.Minute, now),
		"replayed":     notify.Verify("whsec_x", sig, body, 5*time.Minute, now.Add(time.Hour)),
		"malformed":    notify.Verify("whsec_x", "v1=abc", body, 5*time.Minute, now),
	} {
		if err == nil {
			t.Errorf("%s: verified", name)
		}
	}
}

// A held call posts a signed webhook the receiver can verify with the
// secret it was shown once; the body names the call and links to it.
func TestWebhookIsSignedAndDeliveredOnce(t *testing.T) {
	var mu sync.Mutex
	var got []*http.Request
	var bodies [][]byte
	recv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got, bodies = append(got, r), append(bodies, b)
		mu.Unlock()
		w.WriteHeader(204)
	}))
	defer recv.Close()
	f := setup(t, notify.Config{AllowPrivate: true})
	ctx := context.Background()
	ch, secret, err := f.svc.CreateChannel(ctx, f.tenant, notify.ChannelInput{Kind: notify.KindWebhook, Name: "Ops hook",
		URL: recv.URL + "/hooks/conduit", Events: []string{notify.EventHeld}}, by)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, "whsec_") || ch.TargetHint != "127.0.0.1" || strings.Contains(ch.TargetHint, "/hooks") {
		t.Fatalf("channel %+v secret %q", ch, secret)
	}
	f.enqueue(t, notify.EventHeld, heldCall())
	f.enqueue(t, notify.EventDecided, heldCall()) // not subscribed: no row

	// Two dispatchers at once (two gateways): one delivery.
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := f.svc.DispatchDue(ctx); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if len(got) != 1 {
		t.Fatalf("receiver got %d requests", len(got))
	}
	r, body := got[0], bodies[0]
	if err := notify.Verify(secret, r.Header.Get(notify.SignatureHeader), body, time.Minute, time.Now()); err != nil {
		t.Fatalf("signature: %v (%s)", err, r.Header.Get(notify.SignatureHeader))
	}
	if r.Header.Get("X-Conduit-Event") != notify.EventHeld || r.Header.Get("X-Conduit-Delivery") == "" {
		t.Fatalf("headers %v", r.Header)
	}
	var msg map[string]any
	_ = json.Unmarshal(body, &msg)
	call, _ := msg["call"].(map[string]any)
	links, _ := msg["links"].(map[string]any)
	if msg["type"] != notify.EventHeld || msg["workspace"] != f.tenant || call["tool"] != "reset_password" ||
		links["approval"] != "https://conduit.example/app/approvals?call=6f1c2a7e-1111-4222-8333-944455556666" ||
		links["run"] != "https://tracebase.example/runs/r1" || msg["id"] == nil {
		t.Fatalf("body %s", body)
	}
	ds := f.deliveries(t, ch.ID)
	if len(ds) != 1 || ds[0].State() != "delivered" || ds[0].Attempts != 1 || *ds[0].LastStatus != 204 {
		t.Fatalf("deliveries %+v", ds)
	}
	// The list never shows the URL or the secret.
	chs, err := f.svc.Channels(ctx, f.tenant)
	if err != nil || len(chs) != 1 || chs[0].LastDelivery == nil || chs[0].LastDelivery.State() != "delivered" {
		t.Fatalf("channels %+v %v", chs, err)
	}
	raw, _ := json.Marshal(chs)
	if strings.Contains(string(raw), "/hooks/conduit") || strings.Contains(string(raw), secret) {
		t.Fatalf("channel list leaks the target: %s", raw)
	}
}

// 5xx and 429 are retried after 30 s, doubling; a 4xx is final; so is the
// last of MaxAttempts.
func TestRetriesBackOffAndGiveUp(t *testing.T) {
	var calls atomic.Int32
	status := atomic.Int32{}
	status.Store(503)
	recv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(int(status.Load()))
	}))
	defer recv.Close()
	f := setup(t, notify.Config{AllowPrivate: true})
	ctx := context.Background()
	ch, _, err := f.svc.CreateChannel(ctx, f.tenant, notify.ChannelInput{Kind: notify.KindWebhook, Name: "flaky",
		URL: recv.URL}, by)
	if err != nil {
		t.Fatal(err)
	}
	f.enqueue(t, notify.EventHeld, heldCall())
	if _, err := f.svc.DispatchDue(ctx); err != nil {
		t.Fatal(err)
	}
	d := f.deliveries(t, ch.ID)[0]
	if d.State() != "retrying" || d.Attempts != 1 || *d.LastStatus != 503 {
		t.Fatalf("after a 503: %+v", d)
	}
	if wait := time.Until(d.NextAttemptAt); wait < 25*time.Second || wait > 35*time.Second {
		t.Fatalf("first retry in %s, want about 30 s", wait)
	}
	// Not due yet: nothing is sent.
	if _, err := f.svc.DispatchDue(ctx); err != nil || calls.Load() != 1 {
		t.Fatalf("sent before the retry was due: %d", calls.Load())
	}
	f.dueNow(t)
	if _, err := f.svc.DispatchDue(ctx); err != nil {
		t.Fatal(err)
	}
	d = f.deliveries(t, ch.ID)[0]
	if wait := time.Until(d.NextAttemptAt); d.Attempts != 2 || wait < 55*time.Second || wait > 65*time.Second {
		t.Fatalf("second retry: attempts %d in %s", d.Attempts, wait)
	}
	status.Store(200)
	f.dueNow(t)
	if _, err := f.svc.DispatchDue(ctx); err != nil {
		t.Fatal(err)
	}
	if d = f.deliveries(t, ch.ID)[0]; d.State() != "delivered" || d.Attempts != 3 {
		t.Fatalf("after recovery: %+v", d)
	}

	// A 400 is final at once.
	status.Store(400)
	f.enqueue(t, notify.EventHeld, heldCall())
	if _, err := f.svc.DispatchDue(ctx); err != nil {
		t.Fatal(err)
	}
	if d = f.deliveries(t, ch.ID)[0]; d.State() != "failed" || d.Attempts != 1 {
		t.Fatalf("after a 400: %+v", d)
	}

	// MaxAttempts 503s end it.
	status.Store(503)
	f.enqueue(t, notify.EventHeld, heldCall())
	for range notify.MaxAttempts {
		f.dueNow(t)
		if _, err := f.svc.DispatchDue(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if d = f.deliveries(t, ch.ID)[0]; d.State() != "failed" || d.Attempts != notify.MaxAttempts {
		t.Fatalf("after %d tries: %+v", notify.MaxAttempts, d)
	}
	f.dueNow(t)
	before := calls.Load()
	_, _ = f.svc.DispatchDue(ctx)
	if calls.Load() != before {
		t.Fatal("a failed notification was sent again")
	}
}

// Slack gets a fallback text, blocks, and a button to the call.
func TestSlackFormatter(t *testing.T) {
	var body []byte
	recv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte("ok"))
	}))
	defer recv.Close()
	f := setup(t, notify.Config{AllowPrivate: true})
	ctx := context.Background()
	if _, _, err := f.svc.CreateChannel(ctx, f.tenant, notify.ChannelInput{Kind: notify.KindSlack, Name: "#approvals",
		URL: recv.URL}, by); err != nil {
		t.Fatal(err)
	}
	c := heldCall()
	c.Args = json.RawMessage(`{"email":"<script>@x.example"}`)
	f.enqueue(t, notify.EventHeld, c)
	if _, err := f.svc.DispatchDue(ctx); err != nil {
		t.Fatal(err)
	}
	var msg struct {
		Text   string           `json:"text"`
		Blocks []map[string]any `json:"blocks"`
	}
	if err := json.Unmarshal(body, &msg); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	if !strings.Contains(msg.Text, "Approval needed: it-bot wants to run reset_password") || len(msg.Blocks) != 3 {
		t.Fatalf("slack body %s", body)
	}
	details, _ := msg.Blocks[1]["text"].(map[string]any)
	if strings.Contains(string(body), "<script>") || !strings.Contains(details["text"].(string), "&lt;script&gt;@x.example") {
		t.Fatalf("slack mrkdwn not escaped: %s", body)
	}
	if !strings.Contains(string(body), `"url":"https://conduit.example/app/approvals?call=`) {
		t.Fatalf("no button link: %s", body)
	}
}

// Email goes through Resend's API when configured, and to the log with
// EMAIL_LOG_ONLY; without either it fails for good, with a reason.
func TestEmailChannel(t *testing.T) {
	ctx := context.Background()
	var auth string
	var sent map[string]any
	resend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&sent)
		w.WriteHeader(200)
	}))
	defer resend.Close()

	f := setup(t, notify.Config{ResendAPIKey: "re_test", EmailFrom: "Conduit <alerts@conduit.example>", ResendURL: resend.URL})
	if _, _, err := f.svc.CreateChannel(ctx, f.tenant, notify.ChannelInput{Kind: notify.KindEmail, Name: "Admins",
		Recipients: []string{"bad"}}, by); !errors.Is(err, notify.ErrBadChannel) {
		t.Fatalf("bad recipient: %v", err)
	}
	ch, secret, err := f.svc.CreateChannel(ctx, f.tenant, notify.ChannelInput{Kind: notify.KindEmail, Name: "Admins",
		Recipients: []string{" Priya@Acme.example ", "sam@acme.example", "priya@acme.example"}}, by)
	if err != nil || secret != "" || len(ch.Recipients) != 2 || ch.Recipients[0] != "priya@acme.example" {
		t.Fatalf("email channel %+v %q %v", ch, secret, err)
	}
	f.enqueue(t, notify.EventHeld, heldCall())
	if _, err := f.svc.DispatchDue(ctx); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer re_test" || sent["subject"] != "Approval needed: it-bot wants to run reset_password" ||
		!strings.Contains(sent["text"].(string), "/app/approvals?call=") || len(sent["to"].([]any)) != 2 {
		t.Fatalf("resend got %v (%s)", sent, auth)
	}
	if !strings.Contains(sent["html"].(string), "Review the call") {
		t.Fatal("html has no button")
	}

	logOnly := setup(t, notify.Config{EmailLogOnly: true})
	ch2, _, err := logOnly.svc.CreateChannel(ctx, logOnly.tenant, notify.ChannelInput{Kind: notify.KindEmail, Name: "Admins",
		Recipients: []string{"priya@acme.example"}}, by)
	if err != nil {
		t.Fatal(err)
	}
	d, err := logOnly.svc.SendTest(ctx, logOnly.tenant, ch2.ID, by)
	if err != nil || d.State() != "delivered" {
		t.Fatalf("log-only test send: %+v %v", d, err)
	}
	if !strings.Contains(logOnly.logs.String(), "[email:log-only]") || !strings.Contains(logOnly.logs.String(), "priya@acme.example") {
		t.Fatalf("log: %s", logOnly.logs.String())
	}

	off := setup(t, notify.Config{})
	ch3, _, _ := off.svc.CreateChannel(ctx, off.tenant, notify.ChannelInput{Kind: notify.KindEmail, Name: "Admins",
		Recipients: []string{"priya@acme.example"}}, by)
	d, err = off.svc.SendTest(ctx, off.tenant, ch3.ID, by)
	if err != nil || d.State() != "failed" || d.LastError == nil || !strings.Contains(*d.LastError, "RESEND_API_KEY") {
		t.Fatalf("unconfigured email: %+v %v", d, err)
	}
}

// Webhooks only reach public addresses unless told otherwise: a URL that
// resolves to loopback, private or link-local space (cloud metadata) fails
// for good, and https is required.
func TestWebhooksRefusePrivateAddresses(t *testing.T) {
	recv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("a private address was reached")
	}))
	defer recv.Close()
	f := setup(t, notify.Config{})
	ctx := context.Background()
	if _, _, err := f.svc.CreateChannel(ctx, f.tenant, notify.ChannelInput{Kind: notify.KindWebhook, Name: "x",
		URL: recv.URL}, by); !errors.Is(err, notify.ErrBadChannel) {
		t.Fatalf("plain http accepted: %v", err)
	}
	if _, _, err := f.svc.CreateChannel(ctx, f.tenant, notify.ChannelInput{Kind: notify.KindSlack, Name: "x",
		URL: "https://example.com/services/T/B/X"}, by); !errors.Is(err, notify.ErrBadChannel) {
		t.Fatalf("a non-Slack URL accepted for Slack: %v", err)
	}
	for _, target := range []string{"https://127.0.0.1:" + strings.Split(recv.URL, ":")[2], "https://169.254.169.254/latest",
		"https://10.0.0.8/hook", "https://[::1]:9/hook"} {
		ch, _, err := f.svc.CreateChannel(ctx, f.tenant, notify.ChannelInput{Kind: notify.KindWebhook, Name: "x", URL: target}, by)
		if err != nil {
			t.Fatal(err)
		}
		d, err := f.svc.SendTest(ctx, f.tenant, ch.ID, by)
		if err != nil {
			t.Fatal(err)
		}
		if d.State() != "failed" || d.LastError == nil || !strings.Contains(*d.LastError, "private or local address") {
			t.Fatalf("%s: %+v %v", target, d, d.LastError)
		}
	}
}

// Channel changes are admin events; deleting one drops its queue.
func TestChannelChangesAreLogged(t *testing.T) {
	f := setup(t, notify.Config{AllowPrivate: true})
	ctx := context.Background()
	ch, _, err := f.svc.CreateChannel(ctx, f.tenant, notify.ChannelInput{Kind: notify.KindEmail, Name: "Admins",
		Recipients: []string{"a@acme.example"}}, by)
	if err != nil {
		t.Fatal(err)
	}
	off := false
	name := "On-call"
	if _, err := f.svc.UpdateChannel(ctx, f.tenant, ch.ID, notify.ChannelPatch{Enabled: &off, Name: &name}, by); err != nil {
		t.Fatal(err)
	}
	// A disabled channel gets nothing.
	f.enqueue(t, notify.EventHeld, heldCall())
	if ds := f.deliveries(t, ch.ID); len(ds) != 0 {
		t.Fatalf("disabled channel queued %d", len(ds))
	}
	if _, err := f.svc.UpdateChannel(ctx, f.tenant, ch.ID, notify.ChannelPatch{Events: []string{"call.nope"}}, by); !errors.Is(err, notify.ErrBadChannel) {
		t.Fatalf("unknown event: %v", err)
	}
	if err := f.svc.DeleteChannel(ctx, f.tenant, ch.ID, by); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.DeleteChannel(ctx, "someone-else", ch.ID, by); err == nil {
		t.Fatal("deleted twice / across tenants")
	}
	logged, err := adminlog.Recent(ctx, f.pool, f.tenant, 10)
	if err != nil || len(logged) != 3 {
		t.Fatalf("logged %+v %v", logged, err)
	}
	if logged[2].Action != adminlog.ChannelCreate || logged[1].Action != notify.ChannelUpdate || logged[0].Action != adminlog.ChannelDelete ||
		logged[1].Detail["enabled"] != false || logged[1].Detail["name"] != "On-call" {
		t.Fatalf("events %+v", logged)
	}
}
