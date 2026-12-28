package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/samanx10/conduit/gateway/internal/adminlog"
)

const KindSlackApp = "slack_app"

type SlackConfig struct {
	ClientID, ClientSecret, SigningSecret string
	APIURL                                string
}

func (s *Service) SlackEnabled() bool {
	c := s.cfg.Slack
	return s.box != nil && s.cfg.WebURL != "" && c.ClientID != "" && c.ClientSecret != "" && c.SigningSecret != ""
}

var ErrSlackInput = errors.New("invalid or expired Slack request")

func hashString(s string) []byte {
	hash := sha256.Sum256([]byte(s))
	return hash[:]
}

func slackState() string {
	return base64.RawURLEncoding.EncodeToString(randBytes())
}

func randBytes() []byte {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return b
}

func (s *Service) StartSlack(ctx context.Context, tenant, user, browser string) (string, error) {
	if len(browser) < 32 || len(browser) > 120 {
		return "", ErrSlackInput
	}
	state := slackState()
	_, err := s.pool.Exec(ctx, `
		WITH workspace AS (INSERT INTO tenants (id,name) VALUES ($2,$2) ON CONFLICT DO NOTHING)
		INSERT INTO slack_states (hash, tenant_id, user_id, browser_hash, expires_at)
		VALUES ($1, $2, $3, $4, now() + interval '10 minutes')`, hashString(state), tenant, user, hashString(browser))
	if err != nil {
		return "", err
	}
	q := url.Values{
		"client_id": {s.cfg.Slack.ClientID}, "scope": {"chat:write,chat:write.public,incoming-webhook"},
		"redirect_uri": {s.cfg.WebURL + "/oauth/slack/callback"}, "state": {state},
	}
	return "https://slack.com/oauth/v2/authorize?" + q.Encode(), nil
}

type slackReply struct {
	OK      bool                      `json:"ok"`
	Error   string                    `json:"error"`
	Token   string                    `json:"access_token"`
	TS      string                    `json:"ts"`
	Channel string                    `json:"channel"`
	Team    struct{ ID, Name string } `json:"team"`
	Webhook struct {
		Channel, ConfigurationURL string
		ID                        string `json:"channel_id"`
	} `json:"incoming_webhook"`
}

type slackAPIError struct {
	code   string
	status int
}

func (e slackAPIError) Error() string {
	return "Slack refused the request (" + e.code + ")"
}

func slackID(id string) bool {
	if len(id) == 0 || len(id) > 32 {
		return false
	}
	for _, c := range id {
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func (s *Service) slackRequest(ctx context.Context, method, token string, payload any) (slackReply, error) {
	var reply slackReply
	base := s.cfg.Slack.APIURL
	if base == "" {
		base = "https://slack.com/api"
	}
	var body io.Reader
	contentType := "application/json"
	if form, ok := payload.(url.Values); ok {
		contentType = "application/x-www-form-urlencoded"
		body = strings.NewReader(form.Encode())
	} else {
		b, err := json.Marshal(payload)
		if err != nil {
			return reply, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/"+method, body)
	if err != nil {
		return reply, errors.New("invalid Slack API request")
	}
	req.Header.Set("Content-Type", contentType)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := s.send.hooks.Do(req)
	if err != nil {
		return reply, errors.New("Slack did not answer")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return reply, slackAPIError{http.StatusText(resp.StatusCode), resp.StatusCode}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&reply); err != nil {
		return reply, errors.New("Slack returned an unreadable response")
	}
	if !reply.OK {
		switch reply.Error {
		case "invalid_auth", "token_revoked", "account_inactive", "channel_not_found", "not_in_channel", "message_not_found", "cant_update_message", "invalid_grant", "invalid_code":
			return reply, slackAPIError{reply.Error, 200}
		default:
			return reply, slackAPIError{"request_failed", 200}
		}
	}
	return reply, nil
}

func (s *Service) FinishSlack(ctx context.Context, tenant, state, code, browser string, by adminlog.Actor) error {
	var used bool
	err := s.pool.QueryRow(ctx, `
		DELETE FROM slack_states WHERE hash = $1 AND tenant_id = $2 AND user_id = $3
		 AND browser_hash = $4 AND expires_at > now() RETURNING true`,
		hashString(state), tenant, by.ID, hashString(browser)).Scan(&used)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSlackInput
	}
	if err != nil {
		return err
	}
	result, err := s.slackRequest(ctx, "oauth.v2.access", "", url.Values{
		"client_id": {s.cfg.Slack.ClientID}, "client_secret": {s.cfg.Slack.ClientSecret},
		"code": {code}, "redirect_uri": {s.cfg.WebURL + "/oauth/slack/callback"},
	})
	if err != nil || !slackID(result.Team.ID) || !slackID(result.Webhook.ID) || result.Token == "" {
		return fmt.Errorf("%w: Slack did not authorize a channel", ErrSlackInput)
	}
	token, err := s.box.Seal([]byte(result.Token), slackAAD(tenant, result.Team.ID))
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `
		INSERT INTO slack_installs (tenant_id, team_id, team_name, token_sealed, installed_by)
		VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (tenant_id, team_id) DO UPDATE
		SET team_name = excluded.team_name, token_sealed = excluded.token_sealed,
		    installed_by = excluded.installed_by, revoked_at = NULL`,
		tenant, result.Team.ID, result.Team.Name, token, by.ID)
	if err != nil {
		return err
	}
	var id string
	hint := slackLabel(result.Team.Name+" / "+result.Webhook.Channel, 200)
	err = tx.QueryRow(ctx, `
		INSERT INTO notification_channels
			(tenant_id, kind, name, target_sealed, target_hint, events, created_by, slack_team, slack_channel)
		VALUES ($1,'slack_app','Slack approvals',$2,$3,$4,$5,$6,$7)
		ON CONFLICT (tenant_id, slack_team, slack_channel) WHERE kind = 'slack_app'
		DO UPDATE SET target_hint = excluded.target_hint, enabled = true, updated_at = now()
		RETURNING id::text`, tenant, []byte{}, hint, Events, by.ID, result.Team.ID, result.Webhook.ID).Scan(&id)
	if err != nil {
		return err
	}
	err = adminlog.Record(ctx, tx, by.For(tenant, adminlog.ChannelCreate, adminlog.TargetChannel, id,
		map[string]any{"kind": KindSlackApp, "target": hint}))
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func slackAAD(tenant, team string) []byte { return []byte(tenant + "|slack|" + team) }

func ApprovalArgsHash(raw, redacted json.RawMessage) string {
	canonical := func(input json.RawMessage) ([]byte, error) {
		if !json.Valid(input) {
			return nil, ErrSlackInput
		}
		d := json.NewDecoder(bytes.NewReader(input))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil {
			return nil, err
		}
		return json.Marshal(v)
	}
	exact, err := canonical(raw)
	if err != nil {
		return ""
	}
	safe, err := canonical(redacted)
	if err != nil || len([]rune(string(exact))) > 2500 || !bytes.Equal(exact, safe) {
		return ""
	}
	return hex.EncodeToString(hashString(string(exact)))
}

func verifySlack(secret, ts, sig string, raw []byte, now time.Time) bool {
	timestamp, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || now.Sub(time.Unix(timestamp, 0)).Abs() > 5*time.Minute {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = io.WriteString(mac, "v0:"+ts+":")
	_, _ = mac.Write(raw)
	return hmac.Equal([]byte(sig), []byte("v0="+hex.EncodeToString(mac.Sum(nil))))
}
