package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"slices"
	"strings"
	"time"
	"unicode"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/term"
)

const initUsage = "init [--url GATEWAY] [--client NAME] [--server NAME] [--dry-run] [--yes] [--trust-read-only-hints] [--undo]"

type initOptions struct {
	url, profile, client, server string
	dryRun, yes, trust           bool
}

// move is one server being put behind the gateway, with every entry that
// points at it.
type move struct {
	local   *localDefinition
	name    string
	url     string // expanded
	auth    authDoc
	entries []server
	id      string // the workspace's server
	slug    string
	tools   []upstreamTool
}

func cmdInit(ctx context.Context, e *env, args []string) error {
	fs := newFlags(e, "init", initUsage)
	var o initOptions
	fs.StringVar(&o.url, "url", "", "the gateway's URL (default $CONDUIT_API_URL, else the profile's)")
	fs.StringVar(&o.profile, "profile", defaultProfile, "the name to keep this setup under")
	fs.StringVar(&o.client, "client", "", "only this client: claude-code, cursor or claude-desktop")
	fs.StringVar(&o.server, "server", "", "only the server with this name")
	fs.BoolVar(&o.dryRun, "dry-run", false, "show what would move and change nothing")
	fs.BoolVar(&o.yes, "yes", false, "answer yes, except to running tools without approval and to editing shared project files")
	fs.BoolVar(&o.trust, "trust-read-only-hints", false, "let tools their server labels read-only run without approval")
	undo := fs.Bool("undo", false, "put back the client configs the last init changed")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *undo {
		return undoInit(e)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if d := e.getenv("PWD"); d != "" {
		cwd = d // the path the clients saw, symlinks and all
	}
	found, err := discover(e, cwd, o)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		fmt.Fprintln(e.stdout, "Found no MCP servers in Claude Code, Cursor or Claude Desktop here. Nothing changed.")
		return nil
	}
	// Unknown gateway (a first run with --dry-run) counts as remote.
	gateway, gatewayErr := gatewayURL(e, o)
	ready := report(ctx, e, found, gatewayErr == nil && isLocalURL(gateway))
	if len(ready) == 0 {
		fmt.Fprintln(e.stdout, "Nothing to move. Nothing changed.")
		return nil
	}
	if o.dryRun {
		fmt.Fprintf(e.stdout, "Would move %s behind Conduit and rewrite:\n", names(ready, entryName))
		for _, s := range ready {
			fmt.Fprintf(e.stdout, "  %s: %s\n", s.source.label(), s.name)
		}
		return nil
	}
	if !o.yes && !e.stdinTTY {
		return usageErr("there is no terminal to ask at. Use --yes, or --dry-run to look first.")
	}

	// A shared project file is someone else's config too.
	edit := map[string]bool{}
	ready = slices.DeleteFunc(ready, func(s server) bool {
		if !s.source.shared {
			return false
		}
		ok, asked := edit[s.source.path]
		if !asked {
			fmt.Fprintf(e.stdout, "\n%s is a project file, usually shared through git. Teammates would need Conduit too.\n", s.source.path)
			ok = !o.yes && confirm(ctx, e, "Edit it?")
			if !ok {
				fmt.Fprintln(e.stdout, "Leaving it alone: its servers are still reached directly from this project.")
			}
			edit[s.source.path] = ok
		}
		return !ok
	})
	if len(ready) == 0 {
		fmt.Fprintln(e.stdout, "Nothing to move. Nothing changed.")
		return nil
	}
	if !o.yes && !yesByDefault(ctx, e, "Move "+names(ready, entryName)+" behind Conduit?") {
		fmt.Fprintln(e.stdout, "Nothing changed.")
		return nil
	}
	plan, err := credentials(ctx, e, ready, cwd)
	if err != nil {
		return err
	}

	if gatewayErr != nil {
		return gatewayErr
	}
	api, err := login(ctx, e, gateway)
	if err != nil {
		return err
	}
	remote := slices.DeleteFunc(slices.Clone(plan), func(m *move) bool { return m.local != nil })
	if len(remote) > 0 {
		remote, err = connectServers(ctx, e, api, remote)
		if err != nil {
			return err
		}
	}
	hasLocal := slices.ContainsFunc(plan, func(m *move) bool { return m.local != nil })
	if len(remote) == 0 && !hasLocal {
		return failErr("no server could be connected, so no client config was changed.")
	}
	p, grants, err := agentFor(ctx, e, api, gateway, o.profile, remote)
	if err != nil {
		return err
	}
	var locals []*move
	var runnerConfig savedRunner
	if hasLocal {
		locals, runnerConfig, err = connectLocal(ctx, e, api, p, o.profile, plan)
		if err != nil {
			return err
		}
	}
	plan = append(remote, locals...)
	if len(plan) == 0 {
		return failErr("no server could be connected, so no client config was changed.")
	}
	if err := reviewReadOnly(ctx, e, api, o, plan); err != nil {
		return err
	}
	if len(locals) > 0 {
		more, err := addInitialGrants(ctx, api, p, locals)
		if err != nil {
			return err
		}
		grants = append(grants, more...)
	}
	if err := check(ctx, e, p, remote, grants); err != nil {
		return fmt.Errorf("%w\nNo client config was changed", err)
	}
	if len(locals) > 0 {
		if err := saveLocalRunner(e, o.profile, runnerConfig); err != nil {
			return err
		}
	}
	if err := saveProfile(e, o.profile, p); err != nil {
		return err
	}
	if err := rewrite(e, o.profile, plan); err != nil {
		return err
	}
	if held := slices.DeleteFunc(slices.Clone(plan), func(m *move) bool { return m.auth.Kind != "header" }); len(held) > 0 {
		fmt.Fprintf(e.stdout, "\nRotate the tokens %s had here: the old ones still work directly.\n", names(held, moveName))
	}
	return nil
}

// discover reads every client's servers, narrowed by --client and --server.
func discover(e *env, cwd string, o initOptions) ([]server, error) {
	all, err := sources(e, cwd)
	if err != nil {
		return nil, err
	}
	if o.client != "" && !slices.ContainsFunc(all, func(s source) bool { return s.client == o.client }) {
		return nil, usageErr("--client must be claude-code, cursor or claude-desktop.")
	}
	var out []server
	for _, src := range all {
		if o.client != "" && src.client != o.client {
			continue
		}
		list, err := readSource(src)
		if err != nil {
			fmt.Fprintf(e.stderr, "Skipping %s: %v.\n", src.path, err)
			continue
		}
		for _, s := range list {
			if !s.ours() && (o.server == "" || s.name == o.server) {
				out = append(out, s)
			}
		}
	}
	return out, nil
}

// report prints what was found and returns the entries that can move.
func report(ctx context.Context, e *env, found []server, localGateway bool) []server {
	fmt.Fprintf(e.stdout, "Found %s\n", plural(len(found), "MCP server entry"))
	var ready []server
	for _, s := range found {
		state, why := s.classify(localGateway)
		if state == stateReady && len(s.headers) == 0 && asksForSignIn(ctx, s, e.getenv) {
			state = stateSignIn
			s.oauth = true
		}
		if state == stateReady || state == stateLocal || state == stateSignIn {
			ready = append(ready, s)
		}
		if why != "" {
			state += ": " + why
		}
		fmt.Fprintf(e.stdout, "  %-16s %-14s %s\n", s.name, s.source.client, state)
	}
	return ready
}

// asksForSignIn tries an MCP handshake with no credential.
func asksForSignIn(ctx context.Context, s server, getenv func(string) string) bool {
	target, err := s.expand(s.url, getenv, func(string) (string, error) { return "", nil })
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"conduit-init","version":"1"}}}`))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	_ = res.Body.Close()
	return res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden
}

// names lists each name once, for a sentence.
func names[T any](items []T, name func(T) string) string {
	var list []string
	for _, item := range items {
		if n := name(item); !slices.Contains(list, n) {
			list = append(list, n)
		}
	}
	if len(list) > 1 {
		return strings.Join(list[:len(list)-1], ", ") + " and " + list[len(list)-1]
	}
	return strings.Join(list, "")
}

func entryName(s server) string { return s.name }

func moveName(m *move) string { return m.name }

func yesByDefault(ctx context.Context, e *env, question string) bool {
	fmt.Fprintf(e.stderr, "%s [Y/n] ", question)
	switch strings.ToLower(strings.TrimSpace(readAnswer(ctx, e.stdin))) {
	case "", "y", "yes":
		return ctx.Err() == nil
	}
	return false
}

// credentials fills each entry's URL and header the way its client would, and
// groups the entries that reach one server with one credential.
func credentials(ctx context.Context, e *env, entries []server, cwd string) ([]*move, error) {
	asked := map[string]string{}
	ask := func(name string) (string, error) {
		if v, ok := asked[name]; ok {
			return v, nil
		}
		if !e.stdinTTY {
			return "", usageErr("%s is not set. Set it and run conduit init again.", name)
		}
		fmt.Fprintf(e.stderr, "%s is not set. Its value: ", name)
		var v string
		if f, ok := e.stdin.(*os.File); ok {
			raw, err := term.ReadPassword(int(f.Fd()))
			fmt.Fprintln(e.stderr)
			if err != nil {
				return "", err
			}
			v = string(raw)
		} else {
			v = readAnswer(ctx, e.stdin)
		}
		asked[name] = strings.TrimSpace(v)
		return asked[name], nil
	}
	var plan []*move
	stored := false
	for _, s := range entries {
		if s.command != "" {
			def, err := prepareLocal(s, cwd, e.getenv, ask)
			if err != nil {
				return nil, err
			}
			plan = append(plan, &move{name: s.name, auth: authDoc{Kind: "none"}, entries: []server{s}, local: &def})
			continue
		}
		address, err := s.expand(s.url, e.getenv, ask)
		if err != nil {
			return nil, err
		}
		auth := authDoc{Kind: "none"}
		if s.oauth {
			auth.Kind = "oauth"
		}
		for header, v := range s.headers {
			value, err := s.expand(v, e.getenv, ask)
			if err != nil {
				return nil, err
			}
			auth, stored = authDoc{Kind: "header", Header: header, Value: value}, true
		}
		i := slices.IndexFunc(plan, func(m *move) bool { return m.url == address })
		switch {
		case i < 0:
			plan = append(plan, &move{name: s.name, url: address, auth: auth, entries: []server{s}})
		case plan[i].auth == auth:
			plan[i].entries = append(plan[i].entries, s)
		default:
			// The gateway keeps one credential per server: moving this one
			// too would swap the token it uses for another.
			fmt.Fprintf(e.stdout, "  %s stays in %s: it reaches %s with a different credential.\n", s.name, s.source.path, plan[i].name)
		}
	}
	if stored {
		fmt.Fprintln(e.stdout, "The credentials these servers use will be stored, encrypted, in Conduit.")
	}
	return plan, nil
}

func isLocalURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && isLoopback(u.Hostname())
}

func gatewayURL(e *env, o initOptions) (string, error) {
	raw := o.url
	if raw == "" {
		raw = e.getenv("CONDUIT_API_URL")
	}
	if raw == "" {
		all, err := readProfiles(e)
		if err != nil {
			return "", err
		}
		raw = all[o.profile].Gateway
	}
	// newClient checks the URL the same way for every command.
	cl, err := newClient(e, remoteFlags{url: raw, key: "unused"})
	if err != nil {
		return "", err
	}
	return cl.base, nil
}

// slugFor is a short name no server in the workspace has.
func slugFor(name string, taken []string) string {
	base := strings.TrimLeft(strings.Map(func(r rune) rune {
		if r < unicode.MaxASCII && (unicode.IsLower(r) || unicode.IsDigit(r)) {
			return r
		}
		return -1
	}, strings.ToLower(name)), "0123456789")
	if base == "" {
		base = "server"
	}
	base = base[:min(len(base), 16)]
	slug := base
	for n := 2; slices.Contains(taken, slug); n++ {
		suffix := fmt.Sprint(n)
		slug = base[:min(len(base), 16-len(suffix))] + suffix
	}
	return slug
}

// connectServers makes sure the workspace has each server and can read it.
// Ones it can't read stay in the client config.
func connectServers(ctx context.Context, e *env, api *client, plan []*move) ([]*move, error) {
	have, err := api.upstreams(ctx)
	if err != nil {
		return nil, err
	}
	var taken []string
	for _, u := range have {
		taken = append(taken, u.Slug)
	}
	var moved []*move
	for _, m := range plan {
		var got upstreamDetail
		i := slices.IndexFunc(have, func(u upstreamDoc) bool { return u.URL == m.url })
		switch {
		case i < 0:
			slug := slugFor(m.name, taken)
			taken = append(taken, slug)
			got, err = api.upstream(ctx, http.MethodPost, "", map[string]any{"slug": slug, "name": m.name, "url": m.url, "auth": m.auth})
		case have[i].Status != "ok" && m.auth.Kind == "header":
			got, err = api.upstream(ctx, http.MethodPatch, "/"+have[i].ID, map[string]any{"auth": m.auth})
		default:
			got, err = api.upstream(ctx, http.MethodGet, "/"+have[i].ID, nil)
		}
		var refused *apiError
		if errors.As(err, &refused) {
			fmt.Fprintf(e.stdout, "  %s stays: %s\n", m.name, refused.Error())
			continue
		}
		if err != nil {
			return nil, err
		}
		if m.auth.Kind == "oauth" && got.Upstream.Status != "ok" && got.Upstream.AuthKind == "oauth" {
			got, err = waitForUpstreamSignIn(ctx, e, api, m.name, got)
			if err != nil {
				return nil, err
			}
		}
		if got.Upstream.Status != "ok" {
			why := got.Upstream.Status
			if got.Upstream.LastError != nil {
				why = *got.Upstream.LastError
			}
			fmt.Fprintf(e.stdout, "  %s stays: Conduit could not read it (%s). Fix or remove it on the Tools page.\n", m.name, why)
			continue
		}
		m.id, m.slug, m.tools = got.Upstream.ID, got.Upstream.Slug, got.Tools
		moved = append(moved, m)
	}
	return moved, nil
}

// reviewReadOnly asks once about the tools their servers label read-only.
// Nothing runs without approval unless the person says so.
func waitForUpstreamSignIn(ctx context.Context, e *env, api *client, name string, got upstreamDetail) (upstreamDetail, error) {
	web, err := webURL(ctx, api.base)
	if err != nil {
		return got, err
	}
	id := url.PathEscape(got.Upstream.ID)
	link := web + "/app/tools/" + id
	fmt.Fprintf(e.stderr, "Connect %s in your browser to finish moving it.\n  %s\n", name, link)
	openBrowser(link)
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	deadline := time.NewTimer(2 * time.Minute)
	defer deadline.Stop()
	for {
		select {
		case <-ctx.Done():
			return got, ctx.Err()
		case <-deadline.C:
			return got, nil
		case <-tick.C:
			got, err = api.upstream(ctx, http.MethodGet, "/"+id, nil)
			if err != nil || got.Upstream.Status == "ok" {
				return got, err
			}
		}
	}
}

func reviewReadOnly(ctx context.Context, e *env, api *client, o initOptions, plan []*move) error {
	total := 0
	var hinted []string
	for _, m := range plan {
		for _, t := range m.tools {
			if t.ReviewState == "removed" {
				continue
			}
			total++
			if t.ReviewState == "new" && t.ReadOnlyHint {
				hinted = append(hinted, t.Name)
			}
		}
	}
	if len(hinted) == 0 {
		return nil
	}
	trust := o.trust
	if !trust && !o.yes && e.stdinTTY {
		fmt.Fprintf(e.stdout, "\nThe servers label %d of these %d tools as read-only. That is their claim.\n", len(hinted), total)
		for trust = false; ; {
			fmt.Fprint(e.stderr, "  Run those without asking? [y/N/list] ")
			answer := strings.ToLower(strings.TrimSpace(readAnswer(ctx, e.stdin)))
			if answer == "list" || answer == "l" {
				fmt.Fprintf(e.stdout, "  %s\n", strings.Join(hinted, "\n  "))
				continue
			}
			trust = answer == "y" || answer == "yes"
			break
		}
	}
	if !trust {
		fmt.Fprintln(e.stdout, "Every tool waits for approval. Change that on the Tools page.")
		return nil
	}
	for _, m := range plan {
		var reviews []map[string]string
		for _, t := range m.tools {
			if t.ReviewState == "new" && t.ReadOnlyHint {
				reviews = append(reviews, map[string]string{"name": t.Name, "spec_hash": t.SpecHash, "risk": "low"})
			}
		}
		if len(reviews) == 0 {
			continue
		}
		got, err := api.upstream(ctx, http.MethodPost, "/"+m.id+"/review", map[string]any{"tools": reviews})
		if err != nil {
			return fmt.Errorf("review %s's tools: %w", m.name, err)
		}
		m.tools = got.Tools
	}
	fmt.Fprintln(e.stdout, "Everything else waits for approval.")
	return nil
}

// agentName is stable for this person on this machine, so running init again
// finds the same agent.
func agentName() string {
	who, host := "me", "machine"
	if u, err := user.Current(); err == nil && u.Username != "" {
		who = u.Username[strings.LastIndexByte(u.Username, '\\')+1:]
	}
	if h, err := os.Hostname(); err == nil && h != "" {
		host, _, _ = strings.Cut(h, ".")
	}
	name := []rune("cli-" + who + "-" + host)
	return string(name[:min(len(name), 80)])
}

// agentFor finds or makes the agent, grants it every moved tool (held ones
// too, so a risky call asks instead of being invisible) and returns a profile.
func agentFor(ctx context.Context, e *env, api *client, base, profileName string, plan []*move) (profile, []string, error) {
	var tools []string
	for _, m := range plan {
		for _, t := range m.tools {
			if t.ReviewState != "removed" {
				tools = append(tools, t.Name)
			}
		}
	}
	list, err := api.agents(ctx)
	if err != nil {
		return profile{}, nil, err
	}
	p := profile{Gateway: base, AgentName: agentName()}
	i := slices.IndexFunc(list, func(a agentDoc) bool { return a.Name == p.AgentName && a.RevokedAt == nil })
	if i < 0 {
		agent, key, err := api.createAgent(ctx, p.AgentName, tools)
		if err != nil {
			return profile{}, nil, fmt.Errorf("create the agent: %w", err)
		}
		fmt.Fprintf(e.stdout, "Created agent %q.\n", p.AgentName)
		p.AgentID, p.Key, p.ExpiresAt = agent.ID, key.Key, key.ExpiresAt
		return p, tools, nil
	}
	p.AgentID = list[i].ID
	grants := append(slices.Clone(list[i].Grants), tools...)
	slices.Sort(grants)
	grants = slices.Compact(grants)
	if len(grants) != len(list[i].Grants) {
		if err := api.setGrants(ctx, p.AgentID, grants); err != nil {
			return profile{}, nil, fmt.Errorf("grant the tools: %w", err)
		}
	}
	saved, err := readProfiles(e)
	if err != nil {
		return profile{}, nil, err
	}
	// A key with a day left is kept; otherwise a new one.
	if old := saved[profileName]; old.Gateway == base && old.AgentID == p.AgentID && e.now().Add(24*time.Hour).Before(old.ExpiresAt) {
		p.Key, p.ExpiresAt = old.Key, old.ExpiresAt
		return p, tools, nil
	}
	key, err := api.newMCPKey(ctx, p.AgentID)
	if err != nil {
		return profile{}, nil, fmt.Errorf("make a key for the agent: %w", err)
	}
	p.Key, p.ExpiresAt = key.Key, key.ExpiresAt
	return p, tools, nil
}

// check connects as the client will: list the tools, and call one only if it
// takes no required argument and was just marked read-only.
func check(ctx context.Context, e *env, p profile, plan []*move, want []string) error {
	session, err := connectGateway(ctx, p)
	if err != nil {
		return err
	}
	defer session.Close() //nolint:errcheck // done with it
	listed := map[string]bool{}
	for t, err := range session.Tools(ctx, nil) {
		if err != nil {
			return fmt.Errorf("list tools: %w", err)
		}
		listed[t.Name] = true
	}
	for _, name := range want {
		if !listed[name] {
			return failErr("the gateway does not offer %s to the new agent", name)
		}
	}
	for _, m := range plan {
		for _, t := range m.tools {
			if t.ReviewState != "ok" || t.Risk != "low" || len(t.InputSchema.Required) > 0 {
				continue
			}
			res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: t.Name, Arguments: map[string]any{}})
			if err != nil {
				return fmt.Errorf("call %s: %w", t.Name, err)
			}
			verdict := "succeeded"
			if res.IsError {
				verdict = "reached the server, which answered with an error"
			}
			fmt.Fprintf(e.stdout, "Checked: %s listed, a call to %s %s.\n", plural(len(want), "tool"), t.Name, verdict)
			return nil
		}
	}
	fmt.Fprintf(e.stdout, "Checked: %s listed.\n", plural(len(want), "tool"))
	return nil
}
