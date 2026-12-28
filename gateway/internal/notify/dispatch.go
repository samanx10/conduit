package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

// Delivery (CPR-07). The dispatcher claims due outbox rows with FOR UPDATE
// SKIP LOCKED, so any number of gateways share the work and each row is sent
// by one of them at a time. Claiming a row counts the attempt and pushes its
// next_attempt_at out by leaseFor: a gateway that dies mid-send leaves the row
// to be retried after that. The outcome then sets delivered_at, or failed_at
// (a permanent refusal, or MaxAttempts used up), or the next try.

const (
	// MaxAttempts is how many times one notification is tried.
	MaxAttempts = 12
	// FirstRetry is the wait after the first failed try; it doubles after
	// each failure, to at most MaxRetryDelay.
	FirstRetry    = 30 * time.Second
	MaxRetryDelay = time.Hour
	// leaseFor is how long a claimed row is left alone.
	leaseFor = 2 * time.Minute
	// claimBatch is how many rows one claim takes; deliverers send them in parallel.
	claimBatch = 20
	deliverers = 4
	// keepFor is how long delivered and failed rows stay for the Settings list.
	keepFor = 7 * 24 * time.Hour
)

// Backoff is the wait before try n+1 after try n failed (n from 1).
func Backoff(n int) time.Duration {
	d := FirstRetry
	for i := 1; i < n && d < MaxRetryDelay; i++ {
		d *= 2
	}
	return min(d, MaxRetryDelay)
}

// Run delivers due notifications every interval until ctx ends, and prunes
// old ones hourly.
func (s *Service) Run(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = 5 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	var pruned time.Time
	for {
		for {
			n, err := s.dispatch(ctx, 0)
			if err != nil {
				if ctx.Err() == nil {
					s.log.Error("deliver notifications", "error", err)
				}
				break
			}
			if n < claimBatch {
				break
			}
		}
		if time.Since(pruned) > time.Hour {
			if err := s.Prune(ctx); err != nil && ctx.Err() == nil {
				s.log.Error("prune notifications", "error", err)
			}
			pruned = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// DispatchDue delivers what is due now, once (tests and the evals).
func (s *Service) DispatchDue(ctx context.Context) (int, error) {
	total := 0
	for {
		n, err := s.dispatch(ctx, 0)
		total += n
		if err != nil || n < claimBatch {
			return total, err
		}
	}
}

// Prune removes delivered and failed notifications older than a week.
func (s *Service) Prune(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `
		DELETE FROM notification_outbox
		WHERE (delivered_at IS NOT NULL AND delivered_at < now() - $1::double precision * interval '1 second')
		   OR (failed_at IS NOT NULL AND failed_at < now() - $1::double precision * interval '1 second')`,
		keepFor.Seconds())
	if err != nil || !s.SlackEnabled() {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		DELETE FROM slack_link_codes WHERE expires_at < now();
		DELETE FROM slack_states WHERE expires_at < now();
		DELETE FROM slack_actions WHERE created_at < now() - interval '7 days';
		DELETE FROM slack_messages m WHERE NOT EXISTS (
			SELECT 1 FROM tool_calls c WHERE c.id=m.call_id AND c.tenant_id=m.tenant_id
		)`)
	return err
}

type claimed struct {
	channelID, slackTeam, slackChannel string
	enabled                            bool
	id                                 int64
	tenant                             string
	event                              string
	payload                            json.RawMessage
	attempts                           int
	created                            time.Time
	kind                               string
	name                               string
	target                             []byte
	secret                             []byte
	recipients                         []string
}

// dispatch claims due rows (only that row when only > 0) and delivers them.
func (s *Service) dispatch(ctx context.Context, only int64) (int, error) {
	cond, args := "", []any{leaseFor.Seconds()}
	if only > 0 {
		cond, args = " AND id = $2", append(args, only)
	}
	rows, err := s.pool.Query(ctx, `
		UPDATE notification_outbox o
		SET attempts = o.attempts + 1,
			lease_until = now() + $1::double precision * interval '1 second',
			next_attempt_at = now() + $1::double precision * interval '1 second'
		FROM (SELECT id FROM notification_outbox
		      WHERE delivered_at IS NULL AND failed_at IS NULL AND next_attempt_at <= now()`+cond+`
		      ORDER BY next_attempt_at LIMIT `+strconv.Itoa(claimBatch)+` FOR UPDATE SKIP LOCKED) due,
			notification_channels ch
		WHERE o.id = due.id AND ch.id = o.channel_id
		RETURNING o.id, o.tenant_id, o.event, o.payload, o.attempts, o.created_at, ch.kind, ch.name,
			ch.target_sealed, ch.secret_sealed, ch.recipients, ch.id::text,
			coalesce(ch.slack_team, ''), coalesce(ch.slack_channel, ''), ch.enabled`, args...)
	if err != nil {
		return 0, fmt.Errorf("claim notifications: %w", err)
	}
	batch, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (claimed, error) {
		var c claimed
		err := r.Scan(&c.id, &c.tenant, &c.event, &c.payload, &c.attempts, &c.created, &c.kind, &c.name,
			&c.target, &c.secret, &c.recipients, &c.channelID, &c.slackTeam, &c.slackChannel, &c.enabled)
		return c, err
	})
	if err != nil {
		return 0, fmt.Errorf("claim notifications: %w", err)
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, deliverers)
	for _, c := range batch {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			res := s.deliver(ctx, c)
			if err := s.finish(context.WithoutCancel(ctx), c, res); err != nil {
				s.log.Error("record notification outcome", "error", err, "notification", c.id)
			}
		}()
	}
	wg.Wait()
	return len(batch), nil
}

// result is one try's outcome.
type result struct {
	status     int
	err        error
	permanent  bool
	retryAfter time.Duration
}

func (s *Service) finish(ctx context.Context, c claimed, r result) error {
	var status *int
	if r.status != 0 {
		status = &r.status
	}
	if r.err == nil {
		_, err := s.pool.Exec(ctx, `
			UPDATE notification_outbox SET delivered_at = now(), lease_until = NULL, last_status = $2, last_error = NULL
			WHERE id = $1`, c.id, status)
		return err
	}
	msg := r.err.Error()
	if len(msg) > 500 {
		msg = msg[:500]
	}
	if r.permanent || c.attempts >= MaxAttempts {
		s.log.Warn("notification failed for good", "notification", c.id, "channel", c.name, "event", c.event,
			"attempts", c.attempts, "error", msg)
		_, err := s.pool.Exec(ctx, `
			UPDATE notification_outbox SET failed_at = now(), lease_until = NULL, last_status = $2, last_error = $3
			WHERE id = $1`, c.id, status, msg)
		return err
	}
	wait := max(Backoff(c.attempts), r.retryAfter)
	wait = min(wait, MaxRetryDelay)
	_, err := s.pool.Exec(ctx, `
		UPDATE notification_outbox
		SET next_attempt_at = now() + $2::double precision * interval '1 second', lease_until = NULL,
			last_status = $3, last_error = $4
		WHERE id = $1`, c.id, wait.Seconds(), status, msg)
	return err
}

func (s *Service) deliver(ctx context.Context, c claimed) result {
	var p Payload
	if err := json.Unmarshal(c.payload, &p); err != nil {
		return result{err: fmt.Errorf("unreadable payload: %w", err), permanent: true}
	}
	switch c.kind {
	case KindWebhook:
		return s.sendWebhook(ctx, c)
	case KindSlackApp:
		return s.sendSlackApp(ctx, c, p)
	case KindSlack:
		return s.sendSlack(ctx, c, p)
	case KindEmail:
		return s.sendEmail(ctx, c, p)
	default:
		return result{err: fmt.Errorf("unknown channel kind %q", c.kind), permanent: true}
	}
}

func (s *Service) open(c claimed, sealed []byte) (string, error) {
	if s.box == nil {
		return "", ErrNoSecretsKey
	}
	plain, err := s.box.Open(sealed, []byte(c.tenant))
	if err != nil {
		return "", errors.New("could not unseal the channel's URL or secret (was CONDUIT_SECRETS_KEY changed?)")
	}
	return string(plain), nil
}

// Envelope is the webhook body: the payload plus the delivery's id and time.
func envelope(c claimed) ([]byte, error) {
	var m map[string]any
	if err := json.Unmarshal(c.payload, &m); err != nil {
		return nil, err
	}
	m["id"] = strconv.FormatInt(c.id, 10)
	m["created_at"] = c.created.UTC().Format(time.RFC3339)
	return json.Marshal(m)
}

// SignatureHeader carries a webhook body's signature.
const SignatureHeader = "X-Conduit-Signature"

// Sign is the X-Conduit-Signature value for body sent at ts (unix seconds):
// "t=<ts>,v1=<hex HMAC-SHA256 of "<ts>.<body>" keyed by the secret>". A
// receiver recomputes it with its copy of the secret, compares in constant
// time, and refuses timestamps older than a few minutes (replays).
func Sign(secret string, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte("."))
	mac.Write(body)
	return "t=" + strconv.FormatInt(ts, 10) + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}

// Verify checks a signature header against body, refusing one older than
// tolerance. It is what a receiver in Go would run.
func Verify(secret, header string, body []byte, tolerance time.Duration, now time.Time) error {
	var ts int64
	var sig string
	for part := range strings.SplitSeq(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "t":
			ts, _ = strconv.ParseInt(v, 10, 64)
		case "v1":
			sig = v
		}
	}
	if ts == 0 || sig == "" {
		return errors.New("malformed signature header")
	}
	if d := now.Sub(time.Unix(ts, 0)); d > tolerance || d < -tolerance {
		return errors.New("signature timestamp outside the tolerance")
	}
	want := Sign(secret, ts, body)
	_, wantSig, _ := strings.Cut(want, ",v1=")
	if !hmac.Equal([]byte(wantSig), []byte(sig)) {
		return errors.New("signature does not match")
	}
	return nil
}

func (s *Service) sendWebhook(ctx context.Context, c claimed) result {
	target, err := s.open(c, c.target)
	if err != nil {
		return result{err: err, permanent: true}
	}
	secret, err := s.open(c, c.secret)
	if err != nil {
		return result{err: err, permanent: true}
	}
	body, err := envelope(c)
	if err != nil {
		return result{err: err, permanent: true}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return result{err: err, permanent: true}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Conduit-Webhooks/1")
	req.Header.Set("X-Conduit-Event", c.event)
	req.Header.Set("X-Conduit-Delivery", strconv.FormatInt(c.id, 10))
	req.Header.Set(SignatureHeader, Sign(secret, time.Now().Unix(), body))
	return s.post(s.send.hooks, req)
}

func (s *Service) sendSlack(ctx context.Context, c claimed, p Payload) result {
	target, err := s.open(c, c.target)
	if err != nil {
		return result{err: err, permanent: true}
	}
	body, err := json.Marshal(slackMessage(p))
	if err != nil {
		return result{err: err, permanent: true}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return result{err: err, permanent: true}
	}
	req.Header.Set("Content-Type", "application/json")
	return s.post(s.send.hooks, req)
}

func (s *Service) sendEmail(ctx context.Context, c claimed, p Payload) result {
	m := emailMessage(p)
	if s.cfg.ResendAPIKey == "" || s.cfg.EmailFrom == "" {
		if s.cfg.EmailLogOnly {
			s.log.Info("[email:log-only]", "to", strings.Join(c.recipients, ", "), "subject", m.Subject, "text", m.Text)
			return result{}
		}
		return result{err: errors.New("email is not configured: set RESEND_API_KEY and EMAIL_FROM (or EMAIL_LOG_ONLY=1 locally)"),
			permanent: true}
	}
	body, err := json.Marshal(map[string]any{"from": s.cfg.EmailFrom, "to": c.recipients, "subject": m.Subject,
		"text": m.Text, "html": m.HTML})
	if err != nil {
		return result{err: err, permanent: true}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.ResendURL, bytes.NewReader(body))
	if err != nil {
		return result{err: err, permanent: true}
	}
	req.Header.Set("Authorization", "Bearer "+s.cfg.ResendAPIKey)
	req.Header.Set("Content-Type", "application/json")
	return s.post(s.send.email, req)
}

// post sends req and classifies the answer: 2xx delivered; 408, 425, 429 and
// 5xx (and network errors) are tried again; a redirect or any other 4xx is
// permanent, since sending the same thing again would get the same answer.
func (s *Service) post(client *http.Client, req *http.Request) result {
	resp, err := client.Do(req)
	if err != nil {
		var blocked *blockedError
		if errors.As(err, &blocked) {
			return result{err: blocked, permanent: true}
		}
		return result{err: fmt.Errorf("could not reach %s: %w", req.URL.Host, unwrapURLError(err))}
	}
	defer resp.Body.Close()
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
	r := result{status: resp.StatusCode}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return r
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		r.err, r.permanent = fmt.Errorf("the URL answered %d (a redirect); use the final URL", resp.StatusCode), true
	case resp.StatusCode == 408 || resp.StatusCode == 425 || resp.StatusCode == 429 || resp.StatusCode >= 500:
		r.err = fmt.Errorf("answered %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
		if secs, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && secs > 0 {
			r.retryAfter = time.Duration(secs) * time.Second
		}
	default:
		r.err, r.permanent = fmt.Errorf("answered %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet))), true
	}
	return r
}

func unwrapURLError(err error) error {
	var ue interface{ Unwrap() error }
	if errors.As(err, &ue) {
		if inner := ue.Unwrap(); inner != nil {
			return inner
		}
	}
	return err
}

type senders struct {
	// hooks reaches admin-supplied URLs: public addresses only (unless
	// AllowPrivate), no proxy from the environment, no redirects.
	hooks *http.Client
	// email reaches the operator-configured provider.
	email *http.Client
}

func newSenders(s *Service) senders {
	return senders{hooks: safeClient(s.cfg.AllowPrivate, s.cfg.Timeout), email: &http.Client{Timeout: s.cfg.Timeout}}
}

type blockedError struct{ addr string }

func (e *blockedError) Error() string {
	return "the URL resolves to " + e.addr + ", a private or local address; notifications only go to public addresses"
}

// publicAddr reports whether ip is a public unicast address: not loopback,
// private, link-local (cloud metadata lives there), shared (CGNAT),
// unspecified, multicast or reserved.
func publicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, p := range reserved {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("2001:db8::/32"),
}

// safeClient checks the address it actually connects to (after DNS), so a
// name that resolves to a private address, or rebinds to one, is refused.
func safeClient(allowPrivate bool, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		if allowPrivate {
			return nil
		}
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return &blockedError{addr: address}
		}
		ip, err := netip.ParseAddr(host)
		if err != nil || !publicAddr(ip) {
			return &blockedError{addr: host}
		}
		return nil
	}}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: timeout,
			MaxIdleConns:          10,
			IdleConnTimeout:       30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
