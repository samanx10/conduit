// Package notify tells people about held calls (audit findings CPR-07,
// CBE-08, XDX-06; assumption A12).
//
// A workspace adds channels: a signed JSON webhook, a Slack incoming webhook,
// or email to a list of people. Each channel picks the events it wants:
//
//	call.held       a call is waiting for a decision
//	call.decided    a person approved or rejected it
//	call.expired    nobody decided in time
//	call.withdrawn  the agent took it back
//
// The change that causes an event enqueues one notification_outbox row per
// matching channel in its own transaction (Enqueue), so a notification exists
// if and only if the change committed. The dispatcher (dispatch.go) delivers
// the rows with retries: 30 s, doubling, at most an hour apart, for at most
// MaxAttempts tries. Webhook bodies are signed with HMAC-SHA256
// (X-Conduit-Signature, see Sign). Email goes through Resend's HTTP API, or
// to the log with EMAIL_LOG_ONLY=1.
//
// Channel URLs (which are credentials for Slack) and webhook signing secrets
// are sealed with CONDUIT_SECRETS_KEY, bound to the tenant, like BYOK keys.
package notify

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/secrets"
	"github.com/samanx10/conduit/gateway/internal/store"
)

// Events a channel can subscribe to.
const (
	EventHeld      = "call.held"
	EventDecided   = "call.decided"
	EventExpired   = "call.expired"
	EventWithdrawn = "call.withdrawn"
	// EventTest is "Send test": delivered to one channel, whatever it subscribes to.
	EventTest = "channel.test"
)

// Events is every event a channel may subscribe to, in display order.
var Events = []string{EventHeld, EventDecided, EventExpired, EventWithdrawn}

// Channel kinds.
const (
	KindWebhook = "webhook"
	KindSlack   = "slack"
	KindEmail   = "email"
)

// ChannelUpdate is the admin event for a changed channel (name, events,
// recipients, on or off). Create and delete use adminlog's constants.
const ChannelUpdate = adminlog.ChannelUpdate

// MaxRecipients bounds an email channel's list.
const MaxRecipients = 20

var (
	ErrBadChannel = errors.New("bad channel")
	// ErrNoSecretsKey: webhook and Slack channels need CONDUIT_SECRETS_KEY to
	// seal their URL and secret.
	ErrNoSecretsKey = errors.New("notification channels with a URL need CONDUIT_SECRETS_KEY")
)

// Config is how the gateway sends.
type Config struct {
	Slack SlackConfig
	// WebURL is the Conduit web app, for the links in every message.
	WebURL string
	// ResendAPIKey and EmailFrom send email through Resend's HTTP API.
	ResendAPIKey string
	EmailFrom    string
	// EmailLogOnly prints email to the log instead of sending it (local only).
	EmailLogOnly bool
	// ResendURL is Resend's endpoint (tests point it at a local server).
	ResendURL string
	// AllowPrivate lets webhooks reach private, loopback and link-local
	// addresses, and plain http (development and tests only).
	AllowPrivate bool
	// Timeout bounds one delivery attempt.
	Timeout time.Duration
}

// Call is what a notification says about a held call. Args are redacted.
type Call struct {
	SlackHash   string          `json:"slack_args_hash,omitempty"`
	ID          string          `json:"call_id"`
	Tenant      string          `json:"-"`
	AgentID     string          `json:"agent_id"`
	AgentName   string          `json:"agent_name"`
	Tool        string          `json:"tool"`
	Status      string          `json:"status"`
	Args        json.RawMessage `json:"args"`
	TraceID     string          `json:"trace_id,omitempty"`
	TraceURL    string          `json:"trace_url,omitempty"`
	Caller      json.RawMessage `json:"caller,omitempty"`
	RequestedAt time.Time       `json:"requested_at"`
	ExpiresAt   time.Time       `json:"expires_at"`
	DecidedAt   *time.Time      `json:"decided_at,omitempty"`
	DecidedBy   string          `json:"decided_by,omitempty"`
	Reason      string          `json:"reason,omitempty"`
	Executed    bool            `json:"executed"`
	Error       string          `json:"error,omitempty"`
}

// Payload is a notification's body (before delivery adds id and created_at).
type Payload struct {
	Type      string `json:"type"`
	Workspace string `json:"workspace"`
	Call      *Call  `json:"call,omitempty"`
	Message   string `json:"message,omitempty"`
	Links     Links  `json:"links"`
}

type Links struct {
	Server   string `json:"server,omitempty"`
	Approval string `json:"approval,omitempty"`
	Audit    string `json:"audit,omitempty"`
	Run      string `json:"run,omitempty"`
}

// Channel is a channel as the admin API returns it. Never its URL or secret.
type Channel struct {
	ID           string    `json:"id"`
	Kind         string    `json:"kind"`
	Name         string    `json:"name"`
	TargetHint   string    `json:"target_hint"`
	Recipients   []string  `json:"recipients"`
	Events       []string  `json:"events"`
	Enabled      bool      `json:"enabled"`
	CreatedBy    string    `json:"created_by"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	LastDelivery *Delivery `json:"last_delivery"`
	Reconnect    bool      `json:"reconnect,omitempty"`
}

// Delivery is one outbox row: one event for one channel, and how sending it went.
type Delivery struct {
	ID            int64      `json:"id"`
	Event         string     `json:"event"`
	CallID        *string    `json:"call_id"`
	Attempts      int        `json:"attempts"`
	NextAttemptAt time.Time  `json:"next_attempt_at"`
	DeliveredAt   *time.Time `json:"delivered_at"`
	FailedAt      *time.Time `json:"failed_at"`
	LastStatus    *int       `json:"last_status"`
	LastError     *string    `json:"last_error"`
	CreatedAt     time.Time  `json:"created_at"`
}

// State is "delivered", "failed", "retrying" or "queued".
func (d Delivery) State() string {
	switch {
	case d.DeliveredAt != nil:
		return "delivered"
	case d.FailedAt != nil:
		return "failed"
	case d.Attempts > 0:
		return "retrying"
	default:
		return "queued"
	}
}

func (d Delivery) MarshalJSON() ([]byte, error) {
	type plain Delivery
	return json.Marshal(struct {
		plain
		State string `json:"state"`
	}{plain(d), d.State()})
}

type Service struct {
	pool *pgxpool.Pool
	box  *secrets.Box
	cfg  Config
	log  *slog.Logger
	send senders
}

func New(pool *pgxpool.Pool, box *secrets.Box, cfg Config, log *slog.Logger) *Service {
	if cfg.ResendURL == "" {
		cfg.ResendURL = "https://api.resend.com/emails"
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	cfg.WebURL = strings.TrimRight(cfg.WebURL, "/")
	s := &Service{pool: pool, box: box, cfg: cfg, log: log}
	s.send = newSenders(s)
	return s
}

// SealingEnabled reports whether channels with a URL can be created.
func (s *Service) SealingEnabled() bool { return s != nil && s.box != nil }

// Enqueue writes one outbox row per enabled channel of c's tenant that wants
// event, in tx: the change and its notifications commit together.
func (s *Service) Enqueue(ctx context.Context, tx pgx.Tx, event string, c Call) error {
	body, err := json.Marshal(s.payload(event, c))
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO notification_outbox (tenant_id, channel_id, event, call_id, payload)
		SELECT tenant_id, id, $2, $3::uuid,
			CASE WHEN kind = 'slack_app' THEN $4::jsonb ELSE $4::jsonb #- '{call,slack_args_hash}' END
		FROM notification_channels
		WHERE tenant_id = $1 AND (
			(enabled AND $2 = ANY(events)) OR (kind = 'slack_app' AND $2 <> 'call.held')
		)`, c.Tenant, event, nullUUID(c.ID), body); err != nil {
		return fmt.Errorf("enqueue %s: %w", event, err)
	}
	return nil
}

// ApprovalURL is where a person sees a held call: in the inbox while it
// waits, in the history once it is decided.
func ApprovalURL(webURL, callID string, decided bool) string {
	view := ""
	if decided {
		view = "view=history&"
	}
	return webURL + "/app/approvals?" + view + "call=" + url.QueryEscape(callID)
}

func (s *Service) payload(event string, c Call) Payload {
	p := Payload{Type: event, Workspace: c.Tenant, Call: &c}
	if c.ID != "" && s.cfg.WebURL != "" {
		p.Links.Approval = ApprovalURL(s.cfg.WebURL, c.ID, event != EventHeld)
		p.Links.Audit = s.cfg.WebURL + "/app/audit?call_id=" + url.QueryEscape(c.ID)
	}
	p.Links.Run = c.TraceURL
	return p
}

// ChannelInput is a channel to create. URL is for webhook and slack,
// Recipients for email. Events defaults to all of them.
type ChannelInput struct {
	Kind       string
	Name       string
	URL        string
	Recipients []string
	Events     []string
}

var emailPattern = regexp.MustCompile(`^[^@\s<>,;"]{1,64}@[^@\s<>,;"]{1,190}\.[^@\s<>,;".]{2,}$`)

func cleanEvents(in []string) ([]string, error) {
	if len(in) == 0 {
		return slices.Clone(Events), nil
	}
	var out []string
	for _, e := range in {
		if !slices.Contains(Events, e) {
			return nil, fmt.Errorf("%w: unknown event %q", ErrBadChannel, e)
		}
		if !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return out, nil
}

func cleanRecipients(in []string) ([]string, error) {
	var out []string
	for _, r := range in {
		r = strings.ToLower(strings.TrimSpace(r))
		if r == "" {
			continue
		}
		if !emailPattern.MatchString(r) {
			return nil, fmt.Errorf("%w: %q is not an email address", ErrBadChannel, r)
		}
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: add at least one recipient", ErrBadChannel)
	}
	if len(out) > MaxRecipients {
		return nil, fmt.Errorf("%w: at most %d recipients", ErrBadChannel, MaxRecipients)
	}
	return out, nil
}

// checkURL validates a channel URL and returns what the list may show of it.
func (s *Service) checkURL(kind, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || len(raw) > 2048 || u.User != nil {
		return "", fmt.Errorf("%w: enter a full URL such as https://example.com/hooks/conduit", ErrBadChannel)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && s.cfg.AllowPrivate:
	default:
		return "", fmt.Errorf("%w: the URL must start with https://", ErrBadChannel)
	}
	if kind == KindSlack && !s.cfg.AllowPrivate && u.Hostname() != "hooks.slack.com" {
		return "", fmt.Errorf("%w: a Slack incoming webhook URL starts with https://hooks.slack.com/", ErrBadChannel)
	}
	return u.Hostname(), nil
}

func newSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "whsec_" + base64.RawURLEncoding.EncodeToString(b), nil
}

// CreateChannel adds a channel. For a webhook it returns the signing secret,
// which is shown this once.
func (s *Service) CreateChannel(ctx context.Context, tenant string, in ChannelInput, by adminlog.Actor) (Channel, string, error) {
	if tenant == "" {
		return Channel{}, "", store.ErrNoTenant
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || len([]rune(name)) > 80 {
		return Channel{}, "", fmt.Errorf("%w: name must be 1 to 80 characters", ErrBadChannel)
	}
	events, err := cleanEvents(in.Events)
	if err != nil {
		return Channel{}, "", err
	}
	var (
		target, sealedSecret []byte
		hint, secret         string
		recipients           = []string{}
	)
	switch in.Kind {
	case KindWebhook, KindSlack:
		if s.box == nil {
			return Channel{}, "", ErrNoSecretsKey
		}
		if hint, err = s.checkURL(in.Kind, in.URL); err != nil {
			return Channel{}, "", err
		}
		if target, err = s.box.Seal([]byte(strings.TrimSpace(in.URL)), []byte(tenant)); err != nil {
			return Channel{}, "", err
		}
		if in.Kind == KindWebhook {
			if secret, err = newSecret(); err != nil {
				return Channel{}, "", err
			}
			if sealedSecret, err = s.box.Seal([]byte(secret), []byte(tenant)); err != nil {
				return Channel{}, "", err
			}
		}
	case KindEmail:
		if recipients, err = cleanRecipients(in.Recipients); err != nil {
			return Channel{}, "", err
		}
		hint = fmt.Sprintf("%d recipient", len(recipients))
		if len(recipients) != 1 {
			hint += "s"
		}
	default:
		return Channel{}, "", fmt.Errorf("%w: kind must be webhook, slack or email", ErrBadChannel)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Channel{}, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, $1) ON CONFLICT (id) DO NOTHING`, tenant); err != nil {
		return Channel{}, "", err
	}
	var id string
	if err := tx.QueryRow(ctx, `
		INSERT INTO notification_channels (tenant_id, kind, name, target_sealed, target_hint, secret_sealed, recipients,
			events, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING id::text`,
		tenant, in.Kind, name, target, hint, sealedSecret, recipients, events, by.ID).Scan(&id); err != nil {
		return Channel{}, "", fmt.Errorf("create channel: %w", err)
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.ChannelCreate, adminlog.TargetChannel, id,
		map[string]any{"kind": in.Kind, "name": name, "target": hint, "events": events,
			"recipients": len(recipients)})); err != nil {
		return Channel{}, "", err
	}
	ch, err := s.channel(ctx, tx, tenant, id)
	if err != nil {
		return Channel{}, "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return Channel{}, "", err
	}
	return ch, secret, nil
}

// ChannelPatch changes a channel; nil fields stay as they are.
type ChannelPatch struct {
	Name       *string
	Events     []string
	Recipients []string
	Enabled    *bool
}

// UpdateChannel changes a channel's name, events, recipients (email) or
// whether it is on, and logs it (channel.update).
func (s *Service) UpdateChannel(ctx context.Context, tenant, id string, in ChannelPatch, by adminlog.Actor) (Channel, error) {
	if !validUUID(id) {
		return Channel{}, store.ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Channel{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	cur, err := s.channel(ctx, tx, tenant, id)
	if err != nil {
		return Channel{}, err
	}
	detail := map[string]any{}
	next := cur
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" || len([]rune(name)) > 80 {
			return Channel{}, fmt.Errorf("%w: name must be 1 to 80 characters", ErrBadChannel)
		}
		if name != cur.Name {
			next.Name, detail["name"] = name, name
		}
	}
	if in.Events != nil {
		events, err := cleanEvents(in.Events)
		if err != nil {
			return Channel{}, err
		}
		if !slices.Equal(events, cur.Events) {
			next.Events, detail["events"] = events, events
		}
	}
	if in.Recipients != nil {
		if cur.Kind != KindEmail {
			return Channel{}, fmt.Errorf("%w: only an email channel has recipients", ErrBadChannel)
		}
		rec, err := cleanRecipients(in.Recipients)
		if err != nil {
			return Channel{}, err
		}
		if !slices.Equal(rec, cur.Recipients) {
			next.Recipients, detail["recipients"] = rec, len(rec)
		}
	}
	if in.Enabled != nil && *in.Enabled != cur.Enabled {
		next.Enabled, detail["enabled"] = *in.Enabled, *in.Enabled
	}
	if len(detail) == 0 {
		return cur, nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE notification_channels SET name = $3, events = $4, recipients = $5, enabled = $6, updated_at = now()
		WHERE id = $1::uuid AND tenant_id = $2`, id, tenant, next.Name, next.Events, next.Recipients, next.Enabled); err != nil {
		return Channel{}, fmt.Errorf("update channel: %w", err)
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, ChannelUpdate, adminlog.TargetChannel, id, detail)); err != nil {
		return Channel{}, err
	}
	out, err := s.channel(ctx, tx, tenant, id)
	if err != nil {
		return Channel{}, err
	}
	return out, tx.Commit(ctx)
}

// DeleteChannel removes a channel and its undelivered notifications.
func (s *Service) DeleteChannel(ctx context.Context, tenant, id string, by adminlog.Actor) error {
	if !validUUID(id) {
		return store.ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var kind, name, hint string
	err = tx.QueryRow(ctx, `DELETE FROM notification_channels WHERE id = $1::uuid AND tenant_id = $2
		RETURNING kind, name, target_hint`, id, tenant).Scan(&kind, &name, &hint)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("delete channel: %w", err)
	}
	if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.ChannelDelete, adminlog.TargetChannel, id,
		map[string]any{"kind": kind, "name": name, "target": hint})); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const channelColumns = `c.id::text, c.kind, c.name, c.target_hint, c.recipients, c.events, c.enabled, c.created_by,
	c.created_at, c.updated_at,
	d.id, d.event, d.call_id::text, d.attempts, d.next_attempt_at, d.delivered_at, d.failed_at, d.last_status,
	d.last_error, d.created_at, coalesce(i.revoked_at IS NOT NULL, false)`

const channelFrom = ` FROM notification_channels c
	LEFT JOIN slack_installs i ON i.tenant_id=c.tenant_id AND i.team_id=c.slack_team
	LEFT JOIN LATERAL (SELECT * FROM notification_outbox o WHERE o.channel_id = c.id ORDER BY o.id DESC LIMIT 1) d ON true`

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func scanChannel(row pgx.Row) (Channel, error) {
	var c Channel
	var d struct {
		ID            *int64
		Event         *string
		CallID        *string
		Attempts      *int
		NextAttemptAt *time.Time
		DeliveredAt   *time.Time
		FailedAt      *time.Time
		LastStatus    *int
		LastError     *string
		CreatedAt     *time.Time
	}
	err := row.Scan(&c.ID, &c.Kind, &c.Name, &c.TargetHint, &c.Recipients, &c.Events, &c.Enabled, &c.CreatedBy,
		&c.CreatedAt, &c.UpdatedAt, &d.ID, &d.Event, &d.CallID, &d.Attempts, &d.NextAttemptAt, &d.DeliveredAt,
		&d.FailedAt, &d.LastStatus, &d.LastError, &d.CreatedAt, &c.Reconnect)
	if err != nil {
		return c, err
	}
	if d.ID != nil {
		c.LastDelivery = &Delivery{ID: *d.ID, Event: *d.Event, CallID: d.CallID, Attempts: *d.Attempts,
			NextAttemptAt: *d.NextAttemptAt, DeliveredAt: d.DeliveredAt, FailedAt: d.FailedAt, LastStatus: d.LastStatus,
			LastError: d.LastError, CreatedAt: *d.CreatedAt}
	}
	if c.Recipients == nil {
		c.Recipients = []string{}
	}
	return c, nil
}

func (s *Service) channel(ctx context.Context, q querier, tenant, id string) (Channel, error) {
	c, err := scanChannel(q.QueryRow(ctx, `SELECT `+channelColumns+channelFrom+` WHERE c.id = $1::uuid AND c.tenant_id = $2`,
		id, tenant))
	if errors.Is(err, pgx.ErrNoRows) {
		return Channel{}, store.ErrNotFound
	}
	return c, err
}

// Channels lists the tenant's channels, oldest first, each with its latest delivery.
func (s *Service) Channels(ctx context.Context, tenant string) ([]Channel, error) {
	if tenant == "" {
		return nil, store.ErrNoTenant
	}
	rows, err := s.pool.Query(ctx, `SELECT `+channelColumns+channelFrom+` WHERE c.tenant_id = $1 ORDER BY c.created_at`, tenant)
	if err != nil {
		return nil, fmt.Errorf("list channels: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Channel, error) { return scanChannel(r) })
}

// Deliveries lists a channel's latest notifications, newest first.
func (s *Service) Deliveries(ctx context.Context, tenant, id string, limit int) ([]Delivery, error) {
	if !validUUID(id) {
		return nil, store.ErrNotFound
	}
	if _, err := s.channel(ctx, s.pool, tenant, id); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, event, call_id::text, attempts, next_attempt_at, delivered_at, failed_at, last_status, last_error, created_at
		FROM notification_outbox WHERE channel_id = $1::uuid AND tenant_id = $2 ORDER BY id DESC LIMIT $3`, id, tenant, limit)
	if err != nil {
		return nil, fmt.Errorf("list deliveries: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Delivery, error) {
		var d Delivery
		err := r.Scan(&d.ID, &d.Event, &d.CallID, &d.Attempts, &d.NextAttemptAt, &d.DeliveredAt, &d.FailedAt,
			&d.LastStatus, &d.LastError, &d.CreatedAt)
		return d, err
	})
}

// SendTest queues a test message for one channel and tries it at once, so
// the person who clicked "Send test" sees the outcome. A failed try is
// retried like any other notification.
func (s *Service) SendTest(ctx context.Context, tenant, id string, by adminlog.Actor) (Delivery, error) {
	if !validUUID(id) {
		return Delivery{}, store.ErrNotFound
	}
	ch, err := s.channel(ctx, s.pool, tenant, id)
	if err != nil {
		return Delivery{}, err
	}
	who := by.Name
	if who == "" {
		who = by.ID
	}
	p := Payload{Type: EventTest, Workspace: tenant,
		Message: "Test notification from Conduit, sent by " + who + " to the channel \"" + ch.Name + "\"."}
	if s.cfg.WebURL != "" {
		p.Links.Approval = s.cfg.WebURL + "/app/approvals"
	}
	body, err := json.Marshal(p)
	if err != nil {
		return Delivery{}, err
	}
	var outbox int64
	if err := s.pool.QueryRow(ctx, `
		INSERT INTO notification_outbox (tenant_id, channel_id, event, payload) VALUES ($1, $2::uuid, $3, $4)
		RETURNING id`, tenant, id, EventTest, body).Scan(&outbox); err != nil {
		return Delivery{}, fmt.Errorf("queue test: %w", err)
	}
	if _, err := s.dispatch(ctx, outbox); err != nil {
		return Delivery{}, err
	}
	ds, err := s.Deliveries(ctx, tenant, id, 1)
	if err != nil || len(ds) == 0 {
		return Delivery{}, err
	}
	return ds[0], nil
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func validUUID(s string) bool { return uuidPattern.MatchString(s) }

func nullUUID(s string) any {
	if !validUUID(s) {
		return nil
	}
	return s
}
