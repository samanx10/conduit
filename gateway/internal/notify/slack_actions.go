package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type slackInteraction struct {
	Type                string
	Team, User, Channel struct{ ID string }
	Message             struct{ TS string }
	Trigger             string `json:"trigger_id"`
	ResponseURL         string `json:"response_url"`
	Actions             []struct {
		ID    string `json:"action_id"`
		TS    string `json:"action_ts"`
		Value string
	}
	View struct {
		ID       string
		Callback string `json:"callback_id"`
		Metadata string `json:"private_metadata"`
		State    struct {
			Values map[string]map[string]struct{ Value string }
		}
	}
	Event     struct{ Type string }
	TeamID    string `json:"team_id"`
	Challenge string
}

type slackOrigin struct {
	Team, Channel, Message, User, Response string
}

// SlackActions verifies the original bytes before parsing. Tool decisions are
// committed to Postgres before Slack gets a successful acknowledgement.
func (s *Service) SlackActions(w http.ResponseWriter, r *http.Request) {
	if !s.SlackEnabled() {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2500*time.Millisecond)
	defer cancel()
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128<<10))
	if err != nil {
		http.Error(w, "Invalid Slack request", http.StatusBadRequest)
		return
	}
	ts := r.Header.Get("X-Slack-Request-Timestamp")
	sig := r.Header.Get("X-Slack-Signature")
	if !verifySlack(s.cfg.Slack.SigningSecret, ts, sig, raw, time.Now()) {
		http.Error(w, "Invalid Slack signature", http.StatusUnauthorized)
		return
	}
	var payload slackInteraction
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		form, err := url.ParseQuery(string(raw))
		if err != nil || json.Unmarshal([]byte(form.Get("payload")), &payload) != nil {
			http.Error(w, "Invalid Slack payload", http.StatusBadRequest)
			return
		}
	} else if json.Unmarshal(raw, &payload) != nil {
		http.Error(w, "Invalid Slack payload", http.StatusBadRequest)
		return
	}
	if payload.Type == "url_verification" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"challenge": payload.Challenge})
		return
	}
	if payload.Type == "event_callback" && payload.Event.Type == "app_uninstalled" && slackID(payload.TeamID) {
		_, err = s.pool.Exec(ctx, `UPDATE slack_installs SET revoked_at=now() WHERE team_id=$1 AND revoked_at IS NULL`, payload.TeamID)
	} else {
		err = s.acceptSlack(ctx, payload)
	}
	if errors.Is(err, ErrSlackInput) {
		http.Error(w, "Invalid Slack action", http.StatusBadRequest)
	} else if err != nil {
		s.log.Warn("could not accept Slack action", "error", err)
		http.Error(w, "Slack action temporarily unavailable", http.StatusServiceUnavailable)
	} else {
		w.WriteHeader(http.StatusOK)
	}
}

func (s *Service) acceptSlack(ctx context.Context, p slackInteraction) error {
	var origin slackOrigin
	var value slackValue
	var stamp, reason string
	var approve, modal bool
	switch p.Type {
	case "block_actions":
		if len(p.Actions) != 1 {
			return ErrSlackInput
		}
		action := p.Actions[0]
		switch action.ID {
		case "conduit_review":
			return nil
		case "conduit_approve":
			approve = true
		case "conduit_reject":
			modal = true
		default:
			return ErrSlackInput
		}
		origin = slackOrigin{p.Team.ID, p.Channel.ID, p.Message.TS, p.User.ID, p.ResponseURL}
		stamp = action.TS
		if json.Unmarshal([]byte(action.Value), &value) != nil || !validUUID(value.CallID) {
			return ErrSlackInput
		}
	case "view_submission":
		if p.View.Callback != "conduit_reject" || json.Unmarshal([]byte(p.View.Metadata), &origin) != nil ||
			origin.User != p.User.ID || origin.Team != p.Team.ID {
			return ErrSlackInput
		}
		stamp = p.View.ID
		reason = slackLabel(p.View.State.Values["reason"]["reason"].Value, 500)
	default:
		return nil
	}
	if !slackID(origin.Team) || !slackID(origin.Channel) || !slackID(origin.User) ||
		len(origin.Message) > 50 || stamp == "" || len(stamp) > 50 || !s.slackResponseURL(origin.Response) {
		return ErrSlackInput
	}
	var tenant, call string
	var hash *string
	err := s.pool.QueryRow(ctx, `
		SELECT m.tenant_id,m.call_id::text,m.args_hash FROM slack_messages m
		JOIN slack_installs i USING (tenant_id,team_id)
		WHERE m.team_id=$1 AND m.slack_channel=$2 AND m.ts=$3 AND i.revoked_at IS NULL`,
		origin.Team, origin.Channel, origin.Message).Scan(&tenant, &call, &hash)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && value.CallID != "" && value.CallID != call) {
		return ErrSlackInput
	}
	if err != nil {
		return err
	}
	if approve && (hash == nil || value.Hash != *hash) {
		return ErrSlackInput
	}
	if modal {
		meta, err := json.Marshal(origin)
		if err != nil {
			return err
		}
		_, err = s.slackBot(ctx, tenant, origin.Team, "views.open", map[string]any{
			"trigger_id": p.Trigger,
			"view": map[string]any{
				"type": "modal", "callback_id": "conduit_reject", "private_metadata": string(meta),
				"title": slackText("Reject tool call"), "submit": slackText("Reject"), "close": slackText("Cancel"),
				"blocks": []any{map[string]any{"type": "input", "block_id": "reason", "optional": true,
					"label": slackText("Reason"), "element": map[string]any{"type": "plain_text_input", "action_id": "reason", "max_length": 500}}},
			},
		})
		return err
	}
	key := hashString(strings.Join([]string{origin.Team, origin.Channel, origin.Message, origin.User, stamp, p.Type}, "|"))
	sealed, err := s.box.Seal([]byte(origin.Response), key)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO slack_actions (dedupe_key,tenant_id,team_id,call_id,slack_user,approve,args_hash,response_sealed,reason)
		VALUES ($1,$2,$3,$4::uuid,$5,$6,$7,$8,$9) ON CONFLICT DO NOTHING`,
		key, tenant, origin.Team, call, origin.User, approve, value.Hash, sealed, reason)
	return err
}

func (s *Service) slackResponseURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Fragment != "" || len(raw) > 1500 {
		return false
	}
	if s.cfg.AllowPrivate && s.cfg.Slack.APIURL != "" {
		base, _ := url.Parse(s.cfg.Slack.APIURL)
		if base != nil && u.Host == base.Host && u.Scheme == base.Scheme {
			return true
		}
	}
	return u.Scheme == "https" && (u.Host == "hooks.slack.com" || u.Host == "hooks.slack-gov.com") &&
		strings.HasPrefix(u.Path, "/actions/")
}

type SlackDecision struct {
	Tenant, User, CallID, Hash, Reason string
	Approve                            bool
	AdminCount                         int
}

type DecideSlack func(context.Context, SlackDecision) (string, error)

func (s *Service) RunSlack(ctx context.Context, decide DecideSlack) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		for range 10 {
			worked, err := s.ProcessSlackAction(ctx, decide)
			if err != nil && ctx.Err() == nil {
				s.log.Error("handle Slack decision", "error", err)
			}
			if !worked || err != nil {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Service) ProcessSlackAction(ctx context.Context, decide DecideSlack) (bool, error) {
	var d SlackDecision
	var key, sealed []byte
	var team, slackUser string
	var attempts int
	err := s.pool.QueryRow(ctx, `
		UPDATE slack_actions a SET attempts=a.attempts+1,next_at=now()+interval '2 minutes'
		FROM (SELECT dedupe_key FROM slack_actions WHERE done_at IS NULL AND next_at<=now()
		      ORDER BY next_at LIMIT 1 FOR UPDATE SKIP LOCKED) due
		WHERE a.dedupe_key=due.dedupe_key
		RETURNING a.dedupe_key,a.tenant_id,a.team_id,a.call_id::text,a.slack_user,a.approve,
		          a.args_hash,a.response_sealed,a.reason,a.attempts`).Scan(
		&key, &d.Tenant, &team, &d.CallID, &slackUser, &d.Approve, &d.Hash, &sealed, &d.Reason, &attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	message, err := s.applySlackAction(ctx, decide, team, slackUser, d)
	if err != nil && attempts < MaxAttempts {
		return true, err
	}
	if err == nil {
		response, openErr := s.box.Open(sealed, key)
		if openErr == nil {
			if err := s.replySlack(ctx, string(response), message); err != nil {
				// Retrying a decision is safe; it will return the committed status.
				if attempts < MaxAttempts {
					return true, err
				}
				s.log.Warn("Slack private reply failed", "error", err)
			}
		}
	}
	_, err = s.pool.Exec(ctx, `UPDATE slack_actions SET done_at=now() WHERE dedupe_key=$1`, key)
	return true, err
}

func (s *Service) applySlackAction(ctx context.Context, decide DecideSlack, team, slackUser string, d SlackDecision) (string, error) {
	var user, roles *string
	var admins *int
	err := s.pool.QueryRow(ctx, `
		SELECT l.user_id, api_key_creator_role(i.tenant_id,l.user_id), workspace_admin_count(i.tenant_id)
		FROM slack_installs i LEFT JOIN slack_identities l
		ON l.tenant_id=i.tenant_id AND l.team_id=i.team_id AND l.slack_user=$3
		WHERE i.tenant_id=$1 AND i.team_id=$2 AND i.revoked_at IS NULL`, d.Tenant, team, slackUser).Scan(&user, &roles, &admins)
	if errors.Is(err, pgx.ErrNoRows) {
		return "This Slack connection is no longer active.", nil
	}
	if err != nil {
		return "", err
	}
	if user == nil {
		code := slackState()
		_, err := s.pool.Exec(ctx, `
			INSERT INTO slack_link_codes (hash,tenant_id,team_id,slack_user,expires_at)
			VALUES ($1,$2,$3,$4,now()+interval '10 minutes')`, hashString(code), d.Tenant, team, slackUser)
		return "Link your Slack account to Conduit, then click the decision again: " + s.cfg.WebURL + "/app/slack/link?code=" + code, err
	}
	if !isSlackAdmin(roles) || admins == nil || *admins < 1 {
		return "A current workspace admin must decide this call in Conduit.", nil
	}
	d.User, d.AdminCount = *user, *admins
	return decide(ctx, d)
}

func isSlackAdmin(roles *string) bool {
	if roles != nil {
		for role := range strings.SplitSeq(*roles, ",") {
			if role == "owner" || role == "admin" {
				return true
			}
		}
	}
	return false
}

func (s *Service) replySlack(ctx context.Context, raw, message string) error {
	if !s.slackResponseURL(raw) {
		return ErrSlackInput
	}
	body, _ := json.Marshal(map[string]any{"text": message, "response_type": "ephemeral", "replace_original": false, "unfurl_links": false, "unfurl_media": false})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, raw, strings.NewReader(string(body)))
	if err != nil {
		return ErrSlackInput
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := s.send.hooks.Do(req)
	if err != nil {
		return errors.New("Slack private reply unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("Slack private reply returned HTTP %d", res.StatusCode)
	}
	return nil
}

type SlackIdentity struct {
	Team string `json:"team"`
	User string `json:"slack_user"`
}

func (s *Service) SlackLink(ctx context.Context, tenant, code string) (SlackIdentity, error) {
	var id SlackIdentity
	err := s.pool.QueryRow(ctx, `
		SELECT i.team_name,c.slack_user FROM slack_link_codes c JOIN slack_installs i USING (tenant_id,team_id)
		WHERE c.hash=$1 AND c.tenant_id=$2 AND c.expires_at>now() AND i.revoked_at IS NULL`,
		hashString(code), tenant).Scan(&id.Team, &id.User)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrSlackInput
	}
	return id, err
}

func (s *Service) ConfirmSlackLink(ctx context.Context, tenant, user, code string) error {
	var linked bool
	err := s.pool.QueryRow(ctx, `
		WITH used AS (
			DELETE FROM slack_link_codes c USING slack_installs i
			WHERE c.hash=$1 AND c.tenant_id=$2 AND c.expires_at>now()
			  AND (i.tenant_id,i.team_id)=(c.tenant_id,c.team_id) AND i.revoked_at IS NULL
			RETURNING c.tenant_id,c.team_id,c.slack_user
		)
		INSERT INTO slack_identities (tenant_id,team_id,slack_user,user_id)
		SELECT tenant_id,team_id,slack_user,$3 FROM used
		ON CONFLICT (tenant_id,team_id,slack_user) DO UPDATE SET linked_at=now()
		WHERE slack_identities.user_id=excluded.user_id RETURNING true`, hashString(code), tenant, user).Scan(&linked)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSlackInput
	}
	return err
}
