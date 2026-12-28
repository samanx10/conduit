package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/config"
	"github.com/samanx10/conduit/gateway/internal/notify"
	"github.com/samanx10/conduit/gateway/internal/secrets"
	"github.com/samanx10/conduit/gateway/internal/server"
	"github.com/samanx10/conduit/gateway/internal/store"
)

// startOversight wires Phase 8 W3: approval policies (read by stage 6 and by
// decisions), notification channels and their dispatcher, the withdraw_call
// system tool, and the background expirer and sweeper. The goroutines stop
// when ctx ends.
func startOversight(ctx context.Context, cfg config.Config, st *store.Store, api *server.Server, gov *server.Governance, log *slog.Logger) error {
	if gov == nil || gov.Approvals == nil || gov.Registry == nil {
		return nil
	}
	box, err := secrets.FromEnv(cfg.SecretsKey, cfg.Dev)
	if err != nil {
		return err
	}
	o := cfg.Oversight
	notes := notify.New(st.Pool(), box, notify.Config{
		WebURL: o.WebURL, ResendAPIKey: o.ResendAPIKey, EmailFrom: o.EmailFrom, EmailLogOnly: o.EmailLogOnly,
		AllowPrivate: o.AllowPrivate,
		Slack:        notify.SlackConfig{ClientID: o.SlackClientID, ClientSecret: o.SlackClientSecret, SigningSecret: o.SlackSigningSecret},
	}, log)
	policies := approvals.NewPolicies(st.Pool(), approvals.DefaultPolicyCacheTTL)
	gov.Approvals.SetNotifier(notes)
	gov.Approvals.SetPolicies(policies)
	if err := gov.Registry.AddSystem(approvals.WithdrawToolDef, gov.Approvals.WithdrawTool()); err != nil {
		return fmt.Errorf("tool registry: %w", err)
	}
	api.SetOversight(&server.Oversight{Notify: notes, Policies: policies})

	go gov.Approvals.Run(ctx, o.Interval, o.UnknownAfter)
	go notes.Run(ctx, o.NotifyInterval)
	if notes.SlackEnabled() {
		go notes.RunSlack(ctx, api.DecideSlack)
	}
	if gov.Upstreams != nil {
		catalog := gov.Registry
		gov.Upstreams.OAuthFailed = notes.UpstreamAuthFailed
		gov.Upstreams.Changed = func(tenant string) {
			catalog.Invalidate(tenant)
			policies.Invalidate(tenant)
		}
		go gov.Upstreams.Run(ctx)
	}

	email := "resend"
	switch {
	case o.ResendAPIKey == "" && o.EmailLogOnly:
		email = "log only"
	case o.ResendAPIKey == "":
		email = "off (email channels fail until RESEND_API_KEY and EMAIL_FROM are set)"
	}
	if box == nil {
		log.Warn("webhook and Slack notification channels disabled: CONDUIT_SECRETS_KEY is not set (email channels still work)")
	}
	if o.AllowPrivate {
		log.Warn("notification webhooks may reach private addresses and plain http (NOTIFY_ALLOW_PRIVATE or CONDUIT_DEV)")
	}
	log.Info("oversight ready", "expire_every", o.Interval, "unknown_after", o.UnknownAfter,
		"notify_every", o.NotifyInterval, "email", email, "web_url", o.WebURL)
	return nil
}
