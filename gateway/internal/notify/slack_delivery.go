package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

type slackValue struct {
	CallID string `json:"call_id"`
	Hash   string `json:"args_hash,omitempty"`
}

func slackText(text string) map[string]any { return map[string]any{"type": "plain_text", "text": text} }

func slackLabel(text string, limit int) string {
	text = strings.ToValidUTF8(strings.TrimSpace(text), "�")
	runes := []rune(text)
	if len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return text
}

func slackBlocks(c Call, link, hash string) []any {
	summary := slackLabel(fmt.Sprintf("%s · %s\nAgent: %s", c.Tool, c.Status, c.AgentName), 600)
	blocks := []any{map[string]any{"type": "section", "text": slackText(summary)}}
	var buttons []any
	if c.Status == "pending" {
		if hash != "" {
			var compact bytes.Buffer
			_ = json.Compact(&compact, c.Args)
			args := compact.String()
			blocks = append(blocks, map[string]any{"type": "rich_text", "elements": []any{map[string]any{
				"type": "rich_text_preformatted", "elements": []any{map[string]any{"type": "text", "text": args}},
			}}})
			button := slackButton("Approve", "conduit_approve", c.ID, hash)
			button["style"] = "primary"
			button["confirm"] = map[string]any{
				"title":   slackText("Approve tool call?"),
				"text":    slackText(slackLabel("Run "+c.Tool+" with the displayed arguments.", 300)),
				"confirm": slackText("Approve"), "deny": slackText("Cancel"),
			}
			buttons = append(buttons, button)
		}
		buttons = append(buttons, slackButton("Reject", "conduit_reject", c.ID, ""))
	}
	if link != "" {
		buttons = append(buttons, map[string]any{"type": "button", "action_id": "conduit_review", "text": slackText("Review in Conduit"), "url": link})
	}
	if len(buttons) > 0 {
		blocks = append(blocks, map[string]any{"type": "actions", "elements": buttons})
	}
	return blocks
}

func slackButton(label, action, call, hash string) map[string]any {
	value, _ := json.Marshal(slackValue{CallID: call, Hash: hash})
	return map[string]any{"type": "button", "text": slackText(label), "action_id": action, "value": string(value)}
}

func (s *Service) slackToken(ctx context.Context, tenant, team string) (string, []byte, error) {
	var sealed []byte
	err := s.pool.QueryRow(ctx, `SELECT token_sealed FROM slack_installs WHERE tenant_id=$1 AND team_id=$2 AND revoked_at IS NULL`, tenant, team).Scan(&sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, ErrSlackInput
	}
	if err != nil {
		return "", nil, err
	}
	plain, err := s.box.Open(sealed, slackAAD(tenant, team))
	return string(plain), sealed, err
}

func (s *Service) slackBot(ctx context.Context, tenant, team, method string, payload any) (slackReply, error) {
	token, sealed, err := s.slackToken(ctx, tenant, team)
	if err != nil {
		return slackReply{}, err
	}
	reply, err := s.slackRequest(ctx, method, token, payload)
	var apiErr slackAPIError
	if errors.As(err, &apiErr) && (apiErr.code == "invalid_auth" || apiErr.code == "token_revoked" || apiErr.code == "account_inactive") {
		_, revokeErr := s.pool.Exec(ctx, `UPDATE slack_installs SET revoked_at=now() WHERE tenant_id=$1 AND team_id=$2 AND token_sealed=$3`, tenant, team, sealed)
		if revokeErr != nil {
			return slackReply{}, revokeErr
		}
		return slackReply{}, ErrSlackInput
	}
	return reply, err
}

func (s *Service) sendSlackApp(ctx context.Context, c claimed, p Payload) result {
	err := s.deliverSlackApp(ctx, c, p)
	var apiErr slackAPIError
	permanent := errors.Is(err, ErrSlackInput)
	if errors.As(err, &apiErr) {
		permanent = apiErr.code == "not_in_channel" || apiErr.code == "channel_not_found"
	}
	return result{err: err, permanent: permanent}
}

func (s *Service) deliverSlackApp(ctx context.Context, c claimed, p Payload) error {
	if !s.SlackEnabled() {
		return ErrSlackInput
	}
	if p.Call == nil {
		message := slackMessage(p)
		message["channel"] = c.slackChannel
		_, err := s.slackBot(ctx, c.tenant, c.slackTeam, "chat.postMessage", message)
		return err
	}

	var current string
	err := s.pool.QueryRow(ctx, `SELECT status FROM tool_calls WHERE tenant_id=$1 AND id=$2::uuid`, c.tenant, p.Call.ID).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		current = "closed"
	} else if err != nil {
		return err
	}
	p.Call.Status = current
	if c.event == EventHeld {
		if !c.enabled || current != "pending" {
			return nil
		}
		reply, err := s.slackBot(ctx, c.tenant, c.slackTeam, "chat.postMessage", slackAppMessage(*p.Call, c.slackChannel, "", p.Links.Approval, p.Call.SlackHash))
		if err != nil {
			return err
		}
		if reply.TS == "" || reply.Channel != c.slackChannel {
			return ErrSlackInput
		}
		var hash *string
		if p.Call.SlackHash != "" {
			hash = &p.Call.SlackHash
		}
		_, err = s.pool.Exec(ctx, `
			INSERT INTO slack_messages (team_id, slack_channel, ts, tenant_id, channel_id, call_id, args_hash)
			VALUES ($1,$2,$3,$4,$5::uuid,$6::uuid,$7) ON CONFLICT DO NOTHING`,
			c.slackTeam, c.slackChannel, reply.TS, c.tenant, c.channelID, p.Call.ID, hash)
		if err != nil {
			return err
		}
		// A terminal event can be delivered while Slack is posting the held message.
		if err := s.pool.QueryRow(ctx, `SELECT status FROM tool_calls WHERE tenant_id=$1 AND id=$2::uuid`, c.tenant, p.Call.ID).Scan(&p.Call.Status); err != nil {
			return err
		}
		if p.Call.Status == "pending" {
			return nil
		}
	}
	rows, err := s.pool.Query(ctx, `
		SELECT ts FROM slack_messages WHERE tenant_id=$1 AND channel_id=$2::uuid AND call_id=$3::uuid`,
		c.tenant, c.channelID, p.Call.ID)
	if err != nil {
		return err
	}
	timestamps, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	link := ApprovalURL(s.cfg.WebURL, p.Call.ID, true)
	for _, ts := range timestamps {
		_, err := s.slackBot(ctx, c.tenant, c.slackTeam, "chat.update", slackAppMessage(*p.Call, c.slackChannel, ts, link, ""))
		var apiErr slackAPIError
		if err != nil && !(errors.As(err, &apiErr) && apiErr.code == "message_not_found") {
			return err
		}
	}
	return nil
}

func slackAppMessage(call Call, channel, ts, link, hash string) map[string]any {
	msg := map[string]any{
		"channel": channel, "text": "Conduit tool call: " + slackLabel(call.Status, 60),
		"blocks": slackBlocks(call, link, hash), "mrkdwn": false, "unfurl_links": false, "unfurl_media": false,
	}
	if ts != "" {
		msg["ts"] = ts
	}
	return msg
}
