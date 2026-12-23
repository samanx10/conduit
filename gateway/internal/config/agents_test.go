package config

import (
	"testing"
	"time"
)

func TestAgentsDefaults(t *testing.T) {
	t.Setenv("AUTH_ISSUER", "http://web.test:3001")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	a := c.Agents
	if a.PublicURL != "http://localhost:8001" || a.WebURL != "http://web.test:3001" || a.RotateOverlap != 10*time.Minute ||
		a.MaxAgents != 100 || a.MCPKeyTTL != 90*24*time.Hour || a.OAuthIPRatePerMinute != 300 || a.OAuthIPRateBurst != 60 {
		t.Fatalf("defaults = %+v", a)
	}
	t.Setenv("GATEWAY_PUBLIC_URL", "https://gw.example.com/")
	if c, _ = Load(); c.Agents.PublicURL != "https://gw.example.com" {
		t.Fatalf("trailing slash kept: %q", c.Agents.PublicURL)
	}
}

func TestAgentsBounds(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"GATEWAY_PUBLIC_URL", "gateway:8080"},
		{"GATEWAY_PUBLIC_URL", "ftp://x.example"},
		{"GATEWAY_PUBLIC_URL", "https://x.example/?a=1"},
		{"CONDUIT_WEB_URL", "not a url"},
		{"ROTATE_OVERLAP", "25h"},
		{"ROTATE_OVERLAP", "-1s"},
		{"TENANT_MAX_AGENTS", "-1"},
		{"MCP_KEY_TTL", "30m"},
		{"MCP_KEY_TTL", "9000h"},
		{"OAUTH_IP_RATE_PER_MINUTE", "0"},
		{"OAUTH_IP_RATE_BURST", "x"},
	} {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			if _, err := Load(); err == nil {
				t.Fatalf("%s=%q accepted", tc.key, tc.value)
			}
		})
	}
	t.Setenv("ROTATE_OVERLAP", "0s")
	t.Setenv("TENANT_MAX_AGENTS", "0")
	if c, err := Load(); err != nil || c.Agents.RotateOverlap != 0 || c.Agents.MaxAgents != 0 {
		t.Fatalf("zero overlap and no cap: %+v %v", c.Agents, err)
	}
}
