package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// cmdStatus says whether this machine's setup works. With an API key in the
// environment it also lists servers and held calls, which an agent's key
// can't read.
func cmdStatus(ctx context.Context, e *env, args []string) error {
	fs := newFlags(e, "status", "status [--profile NAME]")
	name := fs.String("profile", defaultProfile, "the profile conduit init wrote")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	p, err := loadProfile(e, *name)
	if err != nil {
		return err
	}
	fmt.Fprintf(e.stdout, "Gateway  %s\nAgent    %s\nKey      expires %s\n", p.Gateway, p.AgentName, p.ExpiresAt.Format(time.DateOnly))
	session, err := connectGateway(ctx, p)
	if err != nil {
		return err
	}
	defer session.Close() //nolint:errcheck // done with it
	n := 0
	for _, err := range session.Tools(ctx, nil) {
		if err != nil {
			return fmt.Errorf("list tools: %w", err)
		}
		n++
	}
	fmt.Fprintf(e.stdout, "Tools    %d\n", n)

	key := strings.TrimSpace(e.getenv("CONDUIT_API_KEY"))
	if key == "" {
		fmt.Fprintln(e.stdout, "Set CONDUIT_API_KEY (a read key) to also see servers and calls waiting for approval.")
		return nil
	}
	api := newAPI(p.Gateway, key)
	servers, err := api.servers(ctx)
	if err != nil {
		return reportAPIError(e, err, nil, "list servers")
	}
	for _, s := range servers {
		fmt.Fprintf(e.stdout, "Server   %s: %s, %s, %d to review\n", s.Slug, s.Status, plural(s.Tools, "tool"), s.NeedReview)
	}
	var held struct {
		Approvals []struct {
			ID   string `json:"call_id"`
			Tool string `json:"tool"`
		} `json:"approvals"`
	}
	if err := api.call(ctx, http.MethodGet, "/v1/approvals", url.Values{"status": {"pending"}}, nil, nil, &held); err != nil {
		return reportAPIError(e, err, nil, "list held calls")
	}
	web, err := webURL(ctx, p.Gateway)
	if err != nil {
		return err
	}
	for _, c := range held.Approvals {
		fmt.Fprintf(e.stdout, "Waiting  %s %s\n", c.Tool, approvalURL(web, c.ID))
	}
	return nil
}

// cmdOpen shows one held call in the browser, where a person decides it.
func cmdOpen(ctx context.Context, e *env, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usageErr("usage: conduit open CALL_ID [--profile NAME]")
	}
	fs := newFlags(e, "open", "open CALL_ID [--profile NAME]")
	name := fs.String("profile", defaultProfile, "the profile conduit init wrote")
	if err := parseFlags(fs, args[1:]); err != nil {
		return err
	}
	p, err := loadProfile(e, *name)
	if err != nil {
		return err
	}
	web, err := webURL(ctx, p.Gateway)
	if err != nil {
		return err
	}
	target := approvalURL(web, args[0])
	fmt.Fprintln(e.stdout, target)
	openBrowser(target)
	return nil
}

func approvalURL(web, call string) string {
	return web + "/app/approvals?call=" + url.QueryEscape(call)
}

// webURL is the web app's address as the gateway publishes it.
func webURL(ctx context.Context, gateway string) (string, error) {
	var doc struct {
		WebURL string `json:"web_url"`
	}
	var raw json.RawMessage
	if err := newAPI(gateway, "").call(ctx, http.MethodGet, "/.well-known/conduit", nil, nil, nil, &raw); err != nil {
		return "", err
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", err
	}
	u, err := url.Parse(doc.WebURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", failErr("the gateway did not say where its web app is.")
	}
	return strings.TrimRight(doc.WebURL, "/"), nil
}
