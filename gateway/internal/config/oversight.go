package config

import (
	"fmt"
	"net/url"
	"time"
)

// Oversight is Phase 8 W3's block: notifications, and the background expirer
// and sweeper that give every held call a terminal state.
type Oversight struct {
	SlackClientID, SlackClientSecret, SlackSigningSecret string
	// WebURL is the web app's public address, for the links in notifications
	// (WEB_PUBLIC_URL, default http://localhost:3001).
	WebURL string
	// Email for email channels, through Resend's HTTP API (RESEND_API_KEY,
	// EMAIL_FROM), or printed to the log with EMAIL_LOG_ONLY=1 (local only).
	ResendAPIKey string
	EmailFrom    string
	EmailLogOnly bool
	// AllowPrivate lets webhook channels reach private and loopback addresses
	// and plain http (NOTIFY_ALLOW_PRIVATE=1; on by default with CONDUIT_DEV=1).
	AllowPrivate bool
	// Interval is how often overdue held calls are expired and unfinished
	// runs swept (OVERSIGHT_INTERVAL, default 30s).
	Interval time.Duration
	// UnknownAfter is how long an approved call may go without a recorded
	// result before it is marked execution_unknown (APPROVAL_UNKNOWN_AFTER,
	// default 5m, at least 1m: far longer than a tool's 30 s run limit).
	UnknownAfter time.Duration
	// NotifyInterval is how often due notifications are sent (NOTIFY_INTERVAL, default 5s).
	NotifyInterval time.Duration
}

func loadOversight(c *Config) error {
	o := Oversight{
		SlackClientID: env("SLACK_CLIENT_ID", ""), SlackClientSecret: env("SLACK_CLIENT_SECRET", ""),
		SlackSigningSecret: env("SLACK_SIGNING_SECRET", ""),
		WebURL:             env("WEB_PUBLIC_URL", "http://localhost:3001"),
		ResendAPIKey:       env("RESEND_API_KEY", ""),
		EmailFrom:          env("EMAIL_FROM", ""),
		EmailLogOnly:       env("EMAIL_LOG_ONLY", "") == "1",
	}
	switch env("NOTIFY_ALLOW_PRIVATE", "") {
	case "1":
		o.AllowPrivate = true
	case "0":
	default:
		o.AllowPrivate = c.Dev
	}
	u, err := url.Parse(o.WebURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("WEB_PUBLIC_URL must be an http(s) URL, got %q", o.WebURL)
	}
	if (o.ResendAPIKey == "") != (o.EmailFrom == "") {
		return fmt.Errorf("set both RESEND_API_KEY and EMAIL_FROM, or neither")
	}
	if o.Interval, err = time.ParseDuration(env("OVERSIGHT_INTERVAL", "30s")); err != nil || o.Interval < time.Second || o.Interval > 10*time.Minute {
		return fmt.Errorf("OVERSIGHT_INTERVAL must be a duration between 1s and 10m")
	}
	if o.UnknownAfter, err = time.ParseDuration(env("APPROVAL_UNKNOWN_AFTER", "5m")); err != nil || o.UnknownAfter < time.Minute {
		return fmt.Errorf("APPROVAL_UNKNOWN_AFTER must be a duration of at least 1m")
	}
	if o.NotifyInterval, err = time.ParseDuration(env("NOTIFY_INTERVAL", "5s")); err != nil || o.NotifyInterval < 100*time.Millisecond || o.NotifyInterval > 5*time.Minute {
		return fmt.Errorf("NOTIFY_INTERVAL must be a duration between 100ms and 5m")
	}
	c.Oversight = o
	return nil
}
