package connect_test

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/samanx10/conduit/gateway/internal/connect"
)

func TestURLs(t *testing.T) {
	u := connect.NewURLs("https://gw.example.com/", "https://app.example.com/")
	if u.Gateway != "https://gw.example.com" || u.MCP != "https://gw.example.com/mcp" || u.MCPKey != "https://gw.example.com/mcp/key" ||
		u.Token != "https://gw.example.com/oauth/token" || u.Web != "https://app.example.com" ||
		u.Metadata != "https://gw.example.com/.well-known/oauth-protected-resource/mcp" {
		t.Fatalf("urls = %+v", u)
	}
}

func TestSnippetsWithCredentials(t *testing.T) {
	u := connect.NewURLs("https://gw.example.com", "https://app.example.com")
	c := connect.Build(u, connect.Credentials{ClientID: "agt_1", ClientSecret: "cs_s", MCPKey: "cak_k"})
	s := c.Snippets

	if !strings.Contains(s.ClaudeCode, "export CONDUIT_MCP_KEY='cak_k'") ||
		!strings.Contains(s.ClaudeCode, "claude mcp add --transport http conduit https://gw.example.com/mcp/key") ||
		!strings.Contains(s.ClaudeCode, `--header "Authorization: Bearer $CONDUIT_MCP_KEY"`) {
		t.Fatalf("claude code:\n%s", s.ClaudeCode)
	}

	var cursor struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(s.Cursor), &cursor); err != nil {
		t.Fatal(err)
	}
	if e := cursor.MCPServers["conduit"]; e.URL != "https://gw.example.com/mcp/key" || e.Headers["Authorization"] != "Bearer ${env:CONDUIT_MCP_KEY}" {
		t.Fatalf("cursor: %+v", cursor)
	}

	var desktop struct {
		MCPServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(s.ClaudeDesktop), &desktop); err != nil {
		t.Fatal(err)
	}
	d := desktop.MCPServers["conduit"]
	args := strings.Join(d.Args, " ")
	if d.Command != "npx" || args != "-y mcp-remote https://gw.example.com/mcp/key --header Authorization:${CONDUIT_AUTH_HEADER} --transport http-only --no-oauth" ||
		d.Env["CONDUIT_AUTH_HEADER"] != "Bearer cak_k" {
		t.Fatalf("desktop: %+v", d)
	}
	for _, a := range d.Args {
		if strings.Contains(a, " ") {
			t.Fatalf("an argument has a space (mangled by some launchers): %q", a)
		}
	}

	if !strings.Contains(s.CurlBash, "export CONDUIT_CLIENT_SECRET='cs_s'") || !strings.Contains(s.CurlBash, "client_id=agt_1") ||
		!strings.Contains(s.CurlBash, "https://gw.example.com/oauth/token") || strings.Contains(s.CurlBash, "jq") ||
		!strings.Contains(s.CurlBash, `"method":"tools/list"`) {
		t.Fatalf("curl bash:\n%s", s.CurlBash)
	}
	if !strings.Contains(s.CurlPwsh, "$env:CONDUIT_CLIENT_SECRET = 'cs_s'") || !strings.Contains(s.CurlPwsh, "Invoke-RestMethod -Method Post -Uri 'https://gw.example.com/oauth/token'") ||
		!strings.Contains(s.CurlPwsh, "client_id = 'agt_1'") || !strings.Contains(s.CurlPwsh, "Uri 'https://gw.example.com/mcp'") {
		t.Fatalf("curl pwsh:\n%s", s.CurlPwsh)
	}
	if c.ConnectionString == "" || c.MCPKey != "https://gw.example.com/mcp/key" {
		t.Fatalf("connect = %+v", c)
	}
}

func TestSnippetsWithoutSecretsUsePlaceholders(t *testing.T) {
	u := connect.NewURLs("http://localhost:8001", "http://localhost:3001")
	c := connect.Build(u, connect.Credentials{ClientID: "agt_1"})
	if c.ConnectionString != "" {
		t.Fatal("connection string without a secret")
	}
	s := c.Snippets
	if strings.Contains(s.ClaudeCode, "export") || !strings.Contains(s.ClaudeDesktop, "Bearer <your MCP key>") ||
		strings.Contains(s.CurlBash, "export CONDUIT_CLIENT_SECRET") || strings.Contains(s.ClaudeDesktop, "--allow-http") {
		t.Fatalf("placeholders:\n%s\n%s\n%s", s.ClaudeCode, s.ClaudeDesktop, s.CurlBash)
	}
}

func TestAllowHTTPOnlyOffLoopback(t *testing.T) {
	for url, want := range map[string]bool{
		"http://localhost:8001":        false,
		"http://127.0.0.1:8001":        false,
		"http://[::1]:8001":            false,
		"https://gw.example.com":       false,
		"http://gw.internal:8080":      true,
		"http://192.168.1.10:8001":     true,
		"http://conduit-gateway:8080/": true,
	} {
		s := connect.BuildSnippets(connect.NewURLs(url, "http://web"), connect.Credentials{})
		if got := strings.Contains(s.ClaudeDesktop, "--allow-http"); got != want {
			t.Errorf("%s: --allow-http %v, want %v", url, got, want)
		}
	}
}

func TestConnectionStringRoundTrip(t *testing.T) {
	u := connect.NewURLs("https://gw.example.com", "https://app.example.com")
	s := connect.ConnectionString(u, "agt_1", "cs_secret")
	if !strings.HasPrefix(s, "conduit-connect:v1:") || strings.ContainsAny(s[len("conduit-connect:v1:"):], "+/=") {
		t.Fatalf("not base64url without padding: %q", s)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, "conduit-connect:v1:"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"gateway_url":"https://gw.example.com","web_url":"https://app.example.com","client_id":"agt_1","client_secret":"cs_secret"}` {
		t.Fatalf("payload %s", raw)
	}
	g, w, id, sec, ok := connect.ParseConnectionString(s)
	if !ok || g != u.Gateway || w != u.Web || id != "agt_1" || sec != "cs_secret" {
		t.Fatalf("parse = %q %q %q %q %v", g, w, id, sec, ok)
	}
	padded := "conduit-connect:v1:" + base64.URLEncoding.EncodeToString(raw)
	if _, _, _, _, ok := connect.ParseConnectionString(padded); !ok {
		t.Fatal("padded form refused")
	}
	for _, bad := range []string{"", "conduit-connect:v2:" + s[19:], "conduit-connect:v1:!!", "conduit-connect:v1:" +
		base64.RawURLEncoding.EncodeToString([]byte(`{"gateway_url":"x"}`))} {
		if _, _, _, _, ok := connect.ParseConnectionString(bad); ok {
			t.Fatalf("parsed %q", bad)
		}
	}
}
