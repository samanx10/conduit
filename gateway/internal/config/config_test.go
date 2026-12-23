package config

import "testing"

func TestAgentTokenTTLBounds(t *testing.T) {
	for ttl, ok := range map[string]bool{
		"10m": true, "1m": true, "24h": true,
		"59s": false, "25h": false, "-5m": false, "0s": false,
	} {
		t.Setenv("AGENT_TOKEN_TTL", ttl)
		_, err := Load()
		if (err == nil) != ok {
			t.Errorf("AGENT_TOKEN_TTL=%s: err=%v, want ok=%v", ttl, err, ok)
		}
	}
}
