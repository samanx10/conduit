package notify

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"strings"
	"time"
)

// What each event says, in plain words. One sentence for the headline, the
// details below it, one link to act on.

// Summary is a notification's words: a subject line and the lines under it.
type Summary struct {
	Subject string
	Lines   []string
	// Action is the link's label; Link is where it goes.
	Action string
	Link   string
}

func agentLabel(c *Call) string {
	if c.AgentName != "" {
		return c.AgentName
	}
	if len(c.AgentID) >= 8 {
		return "agent " + c.AgentID[:8]
	}
	return "an agent"
}

func when(t time.Time) string { return t.UTC().Format("2 Jan 2006 15:04 UTC") }

func compactArgs(args json.RawMessage) string {
	if len(args) == 0 {
		return "{}"
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, args); err != nil {
		return string(args)
	}
	out := buf.String()
	if len(out) > 400 {
		out = out[:400] + "…"
	}
	return out
}

func callerLabel(raw json.RawMessage) string {
	var c struct {
		Product string `json:"product"`
		Agent   string `json:"agent"`
		Version string `json:"version"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &c) != nil {
		return ""
	}
	parts := []string{}
	for _, v := range []string{c.Product, c.Agent, c.Version} {
		if v = strings.TrimSpace(v); v != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, " · ")
}

// Describe is what a payload says.
func Describe(p Payload) Summary {
	if p.Type == EventUpstreamAuthFailed {
		return Summary{Subject: "Reconnect an MCP server", Lines: []string{p.Message}, Action: "Open server settings", Link: p.Links.Server}
	}
	if p.Type == EventTest || p.Call == nil {
		msg := p.Message
		if msg == "" {
			msg = "Test notification from Conduit."
		}
		return Summary{Subject: "Conduit: test notification", Lines: []string{msg,
			"If you can read this, the channel works."}, Action: "Open Conduit", Link: p.Links.Approval}
	}
	c := p.Call
	agent := agentLabel(c)
	s := Summary{Link: p.Links.Approval, Action: "Open in Conduit"}
	switch p.Type {
	case EventHeld:
		s.Subject = fmt.Sprintf("Approval needed: %s wants to run %s", agent, c.Tool)
		s.Lines = []string{
			fmt.Sprintf("%s asked to run %s. It waits for a decision until %s.", agent, c.Tool, when(c.ExpiresAt)),
			"Arguments: " + compactArgs(c.Args),
		}
		s.Action = "Review the call"
	case EventDecided:
		verb := c.Status
		if verb == "executing" {
			verb = "approved"
		}
		s.Subject = fmt.Sprintf("%s: %s by %s", strings.ToUpper(verb[:1])+verb[1:], c.Tool, agent)
		line := fmt.Sprintf("%s's call to %s was %s", agent, c.Tool, verb)
		if c.DecidedBy != "" {
			line += " by " + c.DecidedBy
		}
		s.Lines = []string{line + "."}
		if c.Reason != "" {
			s.Lines = append(s.Lines, "Reason: "+c.Reason)
		}
		s.Action = "See the decision"
	case EventExpired:
		s.Subject = fmt.Sprintf("Expired: %s by %s", c.Tool, agent)
		s.Lines = []string{fmt.Sprintf("Nobody decided on %s's call to %s before it expired at %s. It never ran.",
			agent, c.Tool, when(c.ExpiresAt))}
		if c.Reason != "" {
			s.Lines = []string{fmt.Sprintf("%s's call to %s was closed before anyone decided: %s. It never ran.", agent, c.Tool, c.Reason)}
		}
		s.Action = "See the call"
	case EventWithdrawn:
		s.Subject = fmt.Sprintf("Withdrawn: %s by %s", c.Tool, agent)
		line := fmt.Sprintf("%s withdrew its call to %s before anyone decided. It never ran.", agent, c.Tool)
		s.Lines = []string{line}
		if c.Reason != "" {
			s.Lines = append(s.Lines, c.Reason)
		}
		s.Action = "See the call"
	default:
		s.Subject = "Conduit: " + p.Type
	}
	if who := callerLabel(c.Caller); who != "" {
		s.Lines = append(s.Lines, "Caller: "+who)
	}
	if p.Links.Run != "" {
		s.Lines = append(s.Lines, "Run: "+p.Links.Run)
	}
	return s
}

// slackMessage is a Slack incoming-webhook body: a fallback text and blocks.
func slackMessage(p Payload) map[string]any {
	s := Describe(p)
	esc := func(v string) string {
		return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(v)
	}
	lines := make([]string, 0, len(s.Lines))
	for _, l := range s.Lines {
		lines = append(lines, esc(l))
	}
	blocks := []any{
		map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": "*" + esc(s.Subject) + "*"}},
		map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": strings.Join(lines, "\n")}},
	}
	text := esc(s.Subject)
	if s.Link != "" {
		blocks = append(blocks, map[string]any{"type": "actions", "elements": []any{map[string]any{
			"type": "button", "text": map[string]any{"type": "plain_text", "text": s.Action}, "url": s.Link,
		}}})
		text += " <" + s.Link + "|" + esc(s.Action) + ">"
	}
	return map[string]any{"text": text, "blocks": blocks}
}

// Email is a rendered email.
type Email struct {
	Subject string
	Text    string
	HTML    string
}

// emailMessage renders the same words as the web app's auth email: a
// sentence, a button, the raw link.
func emailMessage(p Payload) Email {
	s := Describe(p)
	text := strings.Join(s.Lines, "\n\n")
	if s.Link != "" {
		text += "\n\n" + s.Action + ": " + s.Link
	}
	text += "\n\nConduit"
	muted := "color:#5a6270;font-size:13px;line-height:20px"
	var b strings.Builder
	b.WriteString(`<!doctype html><html lang="en"><body style="margin:0;padding:32px 16px;background:#ffffff;color:#0f1216;` +
		`font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Helvetica,Arial,sans-serif"><div style="max-width:520px;margin:0 auto">`)
	b.WriteString(`<p style="margin:0 0 24px;font-size:15px;font-weight:600">Conduit</p>`)
	b.WriteString(`<p style="margin:0 0 16px;font-size:15px;line-height:24px">` + html.EscapeString(s.Subject) + `</p>`)
	for _, l := range s.Lines {
		b.WriteString(`<p style="margin:0 0 12px;font-size:14px;line-height:22px;word-break:break-word">` + html.EscapeString(l) + `</p>`)
	}
	if s.Link != "" {
		link := html.EscapeString(s.Link)
		b.WriteString(`<p style="margin:24px 0"><a href="` + link + `" style="display:inline-block;padding:12px 20px;` +
			`border-radius:6px;background:#0f1216;color:#ffffff;font-size:14px;font-weight:500;text-decoration:none">` +
			html.EscapeString(s.Action) + `</a></p>`)
		b.WriteString(`<p style="margin:0 0 8px;` + muted + `">Or paste this link into your browser:</p>`)
		b.WriteString(`<p style="margin:0 0 24px;` + muted + `;word-break:break-all"><a href="` + link + `" style="color:#5a6270">` +
			link + `</a></p>`)
	}
	b.WriteString(`<p style="margin:0;` + muted + `">You get this because a Conduit workspace admin added you to a notification channel.</p>`)
	b.WriteString(`</div></body></html>`)
	return Email{Subject: s.Subject, Text: text, HTML: b.String()}
}
