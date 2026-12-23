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

func TestMigrateDatabaseURLFallsBackToDatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://runtime@db/conduit")
	t.Setenv("MIGRATE_DATABASE_URL", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.MigrateDatabaseURL != c.DatabaseURL {
		t.Fatalf("MigrateDatabaseURL = %q, want DATABASE_URL", c.MigrateDatabaseURL)
	}
	t.Setenv("MIGRATE_DATABASE_URL", "postgres://owner@db/conduit")
	if c, _ = Load(); c.MigrateDatabaseURL != "postgres://owner@db/conduit" || c.DatabaseURL != "postgres://runtime@db/conduit" {
		t.Fatalf("got migrate %q, database %q", c.MigrateDatabaseURL, c.DatabaseURL)
	}
}
