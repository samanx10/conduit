package main

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// The gateway's limits and patterns (internal/manifest, routes_agents.go,
// approvals.CheckPolicy). The CLI checks them for fast feedback with line
// numbers; the gateway checks everything again, including what only it knows:
// which tools and presets exist and which agents are already managed.
const (
	maxAgents      = 100
	maxPolicies    = 500
	maxGrants      = 100
	maxGroups      = 20
	maxNameLen     = 80
	maxDescLen     = 500
	maxGroupLen    = 200
	minTTLSeconds  = 60
	maxTTLSeconds  = 30 * 24 * 3600
	maxMCPKeyDays  = 365
	modeAllow      = "allow"
	modeHold       = "hold"
	modeDeny       = "deny"
	everyAgentText = "every agent"
)

var (
	keyPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	toolPattern   = regexp.MustCompile(`^[a-z][a-z0-9_]{1,62}$`)
	commitPattern = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	// idPattern is an agent id (adopt): a UUID, any case.
	idPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

var serverPattern = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)

// checkServer checks what can be known offline; the gateway checks where the
// URL leads.
func checkServer(key string, s *fileServer, bad func(string, string, ...any)) {
	path := "servers." + key
	if !serverPattern.MatchString(key) {
		bad(path, "is not a server's short name: use 1 to 16 lowercase letters and digits, starting with a letter. It starts its tools' names (github__create_issue).")
	}
	if s == nil {
		bad(path, "is empty. A server needs a url.")
		return
	}
	if u, err := url.Parse(s.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		bad(path+".url", "must be the server's full URL, such as https://mcp.example.com/mcp.")
	} else if u.User != nil || u.RawQuery != "" {
		bad(path+".url", "can't hold a user or a query. Declare the header in auth and run conduit server set-credential.")
	}
	if a := s.Auth; a != nil {
		switch {
		case a.Kind != "none" && a.Kind != "header":
			bad(path+".auth.kind", "must be none or header.")
		case a.Kind == "header" && a.Header == "":
			bad(path+".auth.header", "is required with kind header. Most servers use Authorization.")
		case a.Kind == "none" && a.Header != "":
			bad(path+".auth.header", "can't be set with kind none.")
		}
	}
}

const keyRule = "use 1 to 63 lowercase letters, digits and dashes, starting with a letter or digit"

// checkDoc checks a decoded file. Problems stop the command; warnings are
// printed and the command goes on.
func checkDoc(doc *fileDoc, ix *nodeIndex) (problems, warnings []problem) {
	bad := func(path, format string, args ...any) {
		problems = append(problems, ix.at(path, fmt.Sprintf(format, args...)))
	}
	warn := func(path, format string, args ...any) {
		warnings = append(warnings, ix.at(path, fmt.Sprintf(format, args...)))
	}

	switch {
	case doc.Version == nil:
		bad("version", "version is required. Add version: 1 at the top of the file.")
	case *doc.Version != 1:
		bad("version", "this CLI reads version 1 files, not version %d. Update the CLI or the file.", *doc.Version)
	}

	for _, key := range sortedKeys(doc.Servers) {
		checkServer(key, doc.Servers[key], bad)
	}

	if n := len(doc.Agents); n > maxAgents {
		bad("agents", "a file can hold at most %d agents; this one has %d. Split them across files.", maxAgents, n)
	}
	adopted := map[string]string{} // agent id -> the first key that adopts it
	for _, key := range sortedKeys(doc.Agents) {
		a := doc.Agents[key]
		checkAgent(key, a, bad, warn)
		if a == nil || a.Adopt == nil || !idPattern.MatchString(*a.Adopt) {
			continue
		}
		id := strings.ToLower(*a.Adopt)
		if first, dup := adopted[id]; dup {
			bad("agents."+key+".adopt", "agents.%s already adopts agent %s. One key can adopt an agent; remove adopt from one of them.", first, id)
			continue
		}
		adopted[id] = key
	}

	if n := len(doc.Policies); n > maxPolicies {
		bad("policies", "a file can hold at most %d policies; this one has %d.", maxPolicies, n)
	}
	seen := map[string]string{}
	for i, p := range doc.Policies {
		path := fmt.Sprintf("policies[%d]", i)
		if p == nil {
			bad(path, "is empty. A policy needs a tool and a mode: allow, hold or deny.")
			continue
		}
		if !checkPolicy(path, p, bad) {
			continue
		}
		agent, who := "", everyAgentText
		if p.Agent != nil {
			agent, who = *p.Agent, "agent "+*p.Agent
			if _, ok := doc.Agents[agent]; !ok {
				warn(path+".agent", "agent %s is not in this file. The plan checks that it is an agent already managed in code in the workspace.", agent)
			}
		}
		id := p.Tool + "@" + agent
		if first, dup := seen[id]; dup {
			bad(path, "%s already sets %s for %s. Keep one.", first, p.Tool, who)
			continue
		}
		seen[id] = path
	}
	return problems, warnings
}

func checkAgent(key string, a *fileAgent, bad, warn func(path, format string, args ...any)) {
	path := "agents." + key
	if !keyPattern.MatchString(key) {
		bad(path, "%s is not an agent key: %s.", strconv.Quote(key), keyRule)
		return
	}
	if a == nil {
		bad(path, "is empty. Give the agent grants, or a preset.")
		return
	}
	if a.Adopt != nil && !idPattern.MatchString(*a.Adopt) {
		bad(path+".adopt", "adopt must be an agent id, like 3f2b8c1e-5d4a-4c2b-9e7f-0a1b2c3d4e5f: the id of the dashboard agent this key takes over (on its page, or in the export).")
	}
	if a.Name != nil {
		name := strings.TrimSpace(*a.Name)
		if name == "" || len([]rune(name)) > maxNameLen || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			bad(path+".name", "name must be 1 to %d characters on one line.", maxNameLen)
		}
	}
	switch {
	case a.Description != nil && a.DescriptionFile != nil:
		bad(path+".description_file", "set description or description_file, not both.")
	case a.Description != nil:
		if msg := checkDescription(*a.Description); msg != "" {
			bad(path+".description", "description %s", msg)
		}
	}

	if a.Grants == nil && a.Preset == nil {
		bad(path+".grants", "grants is required unless preset is set. An empty list grants nothing.")
	}
	if a.Grants != nil {
		grants := *a.Grants
		if len(grants) > maxGrants {
			bad(path+".grants", "an agent can have at most %d grants; this one lists %d.", maxGrants, len(grants))
		}
		listed := map[string]bool{}
		for i, t := range grants {
			at := fmt.Sprintf("%s.grants[%d]", path, i)
			switch {
			case !toolPattern.MatchString(t):
				bad(at, "%s is not a tool name: lowercase letters, digits and underscores, like search_documents.", strconv.Quote(t))
			case listed[t]:
				warn(at, "%s is listed twice.", t)
			}
			listed[t] = true
		}
	}
	if a.Preset != nil && strings.TrimSpace(*a.Preset) == "" {
		bad(path+".preset", "preset is empty. Name one, like support-triage, or leave it out.")
	}
	if a.Preset != nil && a.Grants != nil {
		warn(path+".preset", "grants is set, so the preset's grants are not used. The preset is still recorded when the agent is created.")
	}

	groups := map[string]bool{}
	for i, g := range a.Groups {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		if len(g) > maxGroupLen || strings.IndexFunc(g, unicode.IsControl) >= 0 {
			bad(fmt.Sprintf("%s.groups[%d]", path, i), "each group must be 1 to %d characters with no control characters.", maxGroupLen)
		}
		groups[g] = true
	}
	if len(groups) > maxGroups {
		bad(path+".groups", "an agent can be in at most %d groups; this one lists %d.", maxGroups, len(groups))
	}

	if k := a.MCPKey; k != nil {
		if k.Days != nil && (*k.Days < 1 || *k.Days > maxMCPKeyDays) {
			bad(path+".mcp_key.days", "an MCP key lasts 1 to %d days.", maxMCPKeyDays)
		}
		if k.Name != nil {
			name := strings.TrimSpace(*k.Name)
			if name == "" || len([]rune(name)) > maxNameLen || strings.IndexFunc(name, unicode.IsControl) >= 0 {
				bad(path+".mcp_key.name", "the key's name must be 1 to %d characters on one line.", maxNameLen)
			}
		}
	}
}

// checkPolicy reports whether the policy is well formed enough to compare
// with the others.
func checkPolicy(path string, p *filePolicy, bad func(path, format string, args ...any)) bool {
	ok := true
	switch {
	case p.Tool == "":
		bad(path+".tool", "tool is required.")
		ok = false
	case !toolPattern.MatchString(p.Tool):
		bad(path+".tool", "%s is not a tool name: lowercase letters, digits and underscores, like reset_password.", strconv.Quote(p.Tool))
		ok = false
	}
	if p.Agent != nil && !keyPattern.MatchString(*p.Agent) {
		bad(path+".agent", "%s is not an agent key. Leave agent out for every agent.", strconv.Quote(*p.Agent))
		ok = false
	}
	distinct := p.RequireDistinct != nil && *p.RequireDistinct
	switch p.Mode {
	case "":
		bad(path+".mode", "mode is required: allow, hold or deny.")
	case modeAllow, modeDeny:
		if p.TTLSeconds != nil || distinct {
			bad(path, "ttl_seconds and require_distinct_from_creator only apply to mode hold.")
		}
	case modeHold:
		if t := p.TTLSeconds; t != nil && (*t < minTTLSeconds || *t > maxTTLSeconds) {
			bad(path+".ttl_seconds", "ttl_seconds must be between %d and %d (30 days).", minTTLSeconds, maxTTLSeconds)
		}
	default:
		bad(path+".mode", "mode must be allow, hold or deny, not %s.", strconv.Quote(p.Mode))
	}
	return ok
}

// checkDescription is "" for a description the gateway accepts, else what is
// wrong with it, to follow "description" or "the file's text".
func checkDescription(s string) string {
	s = strings.TrimSpace(s)
	if len([]rune(s)) > maxDescLen {
		return fmt.Sprintf("must be at most %d characters; it has %d.", maxDescLen, len([]rune(s)))
	}
	if strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) && r != '\n' }) >= 0 {
		return "can't contain control characters such as tabs."
	}
	return ""
}
