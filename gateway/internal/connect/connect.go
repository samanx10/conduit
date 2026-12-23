// Package connect builds what a person pastes into an MCP client to connect
// an agent: per-client snippets, the Tracebase connection string and the
// public URLs (contract K4, assumption A10, audit CUX-02, CUX-04, XDX-01).
//
// Every URL comes from GATEWAY_PUBLIC_URL, never from the request, so a
// snippet shows the address agents can reach, not the one the web app used
// inside a container network (audit XDX-03).
//
// Clients that send a static header (Claude Code, Cursor, Claude Desktop via
// mcp-remote) connect to /mcp/key with an MCP key. That path has no OAuth
// metadata on purpose: some clients start an OAuth sign-in when they find it
// and then drop the configured header (ADR-010). Scripts use the client
// credentials exchange against /oauth/token and /mcp.
//
// Snippet syntax was checked against each client's documentation on
// 2026-12-23: Claude Code `claude mcp add --transport http <name> <url>
// --header "..."`, Cursor mcp.json `url` + `headers` with `${env:NAME}`,
// mcp-remote `--header "Authorization:${VAR}"` with the value in `env` (no
// space after the colon, a Windows argument-quoting workaround) and
// `--no-oauth` for header-only servers.
package connect

import (
	"encoding/base64"
	"encoding/json"
	"net"
	"net/url"
	"strings"
)

// ServerName is the name every snippet registers the server under.
const ServerName = "conduit"

// ConnectionStringPrefix starts a Tracebase connection string (A11).
const ConnectionStringPrefix = "conduit-connect:v1:"

// URLs are the public addresses of one gateway and its web app.
type URLs struct {
	Gateway  string `json:"gateway_url"`
	MCP      string `json:"mcp_url"`
	MCPKey   string `json:"mcp_key_url"`
	Token    string `json:"token_url"`
	Web      string `json:"web_url"`
	Metadata string `json:"resource_metadata_url"`
}

// NewURLs derives every address from the gateway's and web app's public URLs.
func NewURLs(gatewayPublic, webPublic string) URLs {
	g := strings.TrimRight(gatewayPublic, "/")
	return URLs{
		Gateway:  g,
		MCP:      g + "/mcp",
		MCPKey:   g + "/mcp/key",
		Token:    g + "/oauth/token",
		Web:      strings.TrimRight(webPublic, "/"),
		Metadata: g + "/.well-known/oauth-protected-resource/mcp",
	}
}

// Credentials go into the snippets when known (right after create or
// rotation); empty fields become environment-variable placeholders.
type Credentials struct {
	ClientID     string
	ClientSecret string
	MCPKey       string
}

// Snippets are ready to paste, one per client (K4).
type Snippets struct {
	ClaudeCode    string `json:"claude_code"`
	Cursor        string `json:"cursor"`
	ClaudeDesktop string `json:"claude_desktop"`
	CurlBash      string `json:"curl_bash"`
	CurlPwsh      string `json:"curl_pwsh"`
}

// Connect is the `connect` object of POST /v1/agents (K4).
type Connect struct {
	URLs
	// ConnectionString is set only when the client secret is known.
	ConnectionString string   `json:"connection_string,omitempty"`
	Snippets         Snippets `json:"snippets"`
}

// Build makes the whole connect object.
func Build(u URLs, c Credentials) Connect {
	out := Connect{URLs: u, Snippets: BuildSnippets(u, c)}
	if c.ClientID != "" && c.ClientSecret != "" {
		out.ConnectionString = ConnectionString(u, c.ClientID, c.ClientSecret)
	}
	return out
}

// BuildSnippets renders each client's configuration.
func BuildSnippets(u URLs, c Credentials) Snippets {
	clientID := c.ClientID
	if clientID == "" {
		clientID = "<client_id>"
	}
	return Snippets{
		ClaudeCode:    claudeCode(u, c.MCPKey),
		Cursor:        cursor(u),
		ClaudeDesktop: claudeDesktop(u, c.MCPKey),
		CurlBash:      curlBash(u, clientID, c.ClientSecret),
		CurlPwsh:      curlPwsh(u, clientID, c.ClientSecret),
	}
}

func claudeCode(u URLs, key string) string {
	lines := []string{}
	if key != "" {
		lines = append(lines, "export CONDUIT_MCP_KEY='"+key+"'")
	}
	lines = append(lines,
		"claude mcp add --transport http "+ServerName+" "+u.MCPKey+" \\",
		`  --header "Authorization: Bearer $CONDUIT_MCP_KEY"`)
	return strings.Join(lines, "\n")
}

func cursor(u URLs) string {
	return indentJSON(map[string]any{"mcpServers": map[string]any{ServerName: map[string]any{
		"url":     u.MCPKey,
		"headers": map[string]string{"Authorization": "Bearer ${env:CONDUIT_MCP_KEY}"},
	}}})
}

func claudeDesktop(u URLs, key string) string {
	if key == "" {
		key = "<your MCP key>"
	}
	args := []string{"-y", "mcp-remote", u.MCPKey, "--header", "Authorization:${CONDUIT_AUTH_HEADER}",
		"--transport", "http-only", "--no-oauth"}
	if needsAllowHTTP(u.MCPKey) {
		args = append(args, "--allow-http")
	}
	return indentJSON(map[string]any{"mcpServers": map[string]any{ServerName: map[string]any{
		"command": "npx",
		"args":    args,
		"env":     map[string]string{"CONDUIT_AUTH_HEADER": "Bearer " + key},
	}}})
}

// needsAllowHTTP: mcp-remote refuses plain http except on loopback.
func needsAllowHTTP(raw string) bool {
	p, err := url.Parse(raw)
	if err != nil || p.Scheme != "http" {
		return false
	}
	host := p.Hostname()
	if host == "localhost" {
		return false
	}
	ip := net.ParseIP(host)
	return ip == nil || !ip.IsLoopback()
}

// jsonRPCList is the request both curl snippets send: list the tools this
// agent may call.
const jsonRPCList = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

func curlBash(u URLs, clientID, secret string) string {
	lines := []string{}
	if secret != "" {
		lines = append(lines, "export CONDUIT_CLIENT_SECRET='"+secret+"'")
	} else {
		lines = append(lines, "# CONDUIT_CLIENT_SECRET is the secret shown when the agent was created")
	}
	lines = append(lines,
		"# 1. Trade the client credentials for a token (valid for minutes; repeat when it expires)",
		"CONDUIT_TOKEN=$(curl -s "+u.Token+" \\",
		"  -d grant_type=client_credentials \\",
		"  -d client_id="+clientID+" \\",
		`  --data-urlencode client_secret="$CONDUIT_CLIENT_SECRET" \`,
		`  | sed -n 's/.*"access_token":"\([^"]*\)".*/\1/p')`,
		"# 2. List the tools this agent may call",
		"curl -s "+u.MCP+" \\",
		`  -H "Authorization: Bearer $CONDUIT_TOKEN" \`,
		`  -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \`,
		"  -d '"+jsonRPCList+"'")
	return strings.Join(lines, "\n")
}

func curlPwsh(u URLs, clientID, secret string) string {
	lines := []string{}
	if secret != "" {
		lines = append(lines, "$env:CONDUIT_CLIENT_SECRET = '"+secret+"'")
	} else {
		lines = append(lines, "# $env:CONDUIT_CLIENT_SECRET is the secret shown when the agent was created")
	}
	lines = append(lines,
		"# 1. Trade the client credentials for a token (valid for minutes; repeat when it expires)",
		"$token = (Invoke-RestMethod -Method Post -Uri '"+u.Token+"' -Body @{",
		"  grant_type = 'client_credentials'; client_id = '"+clientID+"'; client_secret = $env:CONDUIT_CLIENT_SECRET",
		"}).access_token",
		"# 2. List the tools this agent may call",
		"Invoke-RestMethod -Method Post -Uri '"+u.MCP+"' -ContentType 'application/json' `",
		"  -Headers @{ Authorization = \"Bearer $token\"; Accept = 'application/json, text/event-stream' } `",
		"  -Body '"+jsonRPCList+"'")
	return strings.Join(lines, "\n")
}

// connectionPayload is the JSON inside a connection string. Field order is
// part of the format (A11): gateway_url, web_url, client_id, client_secret.
type connectionPayload struct {
	GatewayURL   string `json:"gateway_url"`
	WebURL       string `json:"web_url"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

// ConnectionString is conduit-connect:v1:<base64url, no padding, of the
// JSON {gateway_url, web_url, client_id, client_secret}>. It carries the
// secret: show it once, and in a Tracebase deep link only in the fragment.
func ConnectionString(u URLs, clientID, secret string) string {
	b, _ := json.Marshal(connectionPayload{GatewayURL: u.Gateway, WebURL: u.Web, ClientID: clientID, ClientSecret: secret})
	return ConnectionStringPrefix + base64.RawURLEncoding.EncodeToString(b)
}

// ParseConnectionString is the inverse (tests and tools; Tracebase has its
// own). Padded base64url is accepted too.
func ParseConnectionString(s string) (gatewayURL, webURL, clientID, secret string, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(s), ConnectionStringPrefix)
	if !found {
		return "", "", "", "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(rest, "="))
	if err != nil {
		return "", "", "", "", false
	}
	var p connectionPayload
	if err := json.Unmarshal(raw, &p); err != nil || p.GatewayURL == "" || p.ClientID == "" || p.ClientSecret == "" {
		return "", "", "", "", false
	}
	return p.GatewayURL, p.WebURL, p.ClientID, p.ClientSecret, true
}

// indentJSON pretty-prints without HTML escaping, so "<" and "&" stay readable.
func indentJSON(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	return strings.TrimRight(b.String(), "\n")
}
