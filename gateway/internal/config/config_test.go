package config

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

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

func TestMissingListsEveryRequiredVariable(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	got := Missing(env(map[string]string{"REDIS_URL": "redis://r:6379/0"}))
	want := []string{"DATABASE_URL", "AUTH_JWKS_URL", "AUTH_ISSUER", "CONDUIT_AGENT_SIGNING_KEY"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("missing %v, want %v", got, want)
	}
	if got := Missing(env(map[string]string{"CONDUIT_DEV": "1"})); len(got) != 0 {
		t.Fatalf("CONDUIT_DEV=1 still wants %v", got)
	}
	all := map[string]string{
		"DATABASE_URL": "postgres://u:p@db/conduit", "REDIS_URL": "redis://r", "AUTH_JWKS_URL": "https://w/jwks",
		"AUTH_ISSUER": "https://w", "CONDUIT_DEV_EPHEMERAL_AGENT_KEY": "1",
	}
	if got := Missing(env(all)); len(got) != 0 {
		t.Fatalf("an explicit ephemeral agent key still wants %v", got)
	}
	all["CONDUIT_DEV_EPHEMERAL_AGENT_KEY"] = ""
	all["DATABASE_URL"] = "   "
	if got := Missing(env(all)); strings.Join(got, ",") != "DATABASE_URL,CONDUIT_AGENT_SIGNING_KEY" {
		t.Fatalf("blank values count as unset: %v", got)
	}

	// The process-level check fails fast with the whole list in one message.
	for _, k := range append(Required, "CONDUIT_DEV", "CONDUIT_DEV_EPHEMERAL_AGENT_KEY") {
		t.Setenv(k, "")
	}
	err := CheckRequired()
	if err == nil || !strings.Contains(err.Error(), strings.Join(Required, ", ")) {
		t.Fatalf("CheckRequired: %v", err)
	}
	t.Setenv("CONDUIT_DEV", "1")
	if err := CheckRequired(); err != nil {
		t.Fatal(err)
	}
}

func TestPoolSettings(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.DB.MaxConns != 20 || c.DB.StatementTimeout != 5*time.Second || c.DB.LockTimeout != 2*time.Second || c.DB.MinIdleConns != 2 {
		t.Fatalf("defaults: %+v", c.DB)
	}
	t.Setenv("DB_MAX_CONNS", "8")
	t.Setenv("DB_STATEMENT_TIMEOUT", "0")
	if c, err = Load(); err != nil || c.DB.MaxConns != 8 || c.DB.StatementTimeout != 0 {
		t.Fatalf("overrides: %+v %v", c.DB, err)
	}
	for k, v := range map[string]string{
		"DB_MAX_CONNS": "0", "DB_MIN_IDLE_CONNS": "99", "DB_LOCK_TIMEOUT": "soon", "DB_HEALTH_CHECK": "10ms",
	} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, v)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), k) {
				t.Fatalf("%s=%s: %v", k, v, err)
			}
		})
	}
}

func TestSummaryHidesSecrets(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://conduit_gateway_login:hunter2@db:5432/conduit?sslmode=require&password=hunter3")
	t.Setenv("REDIS_URL", "redis://:redispass@redis:6379/0")
	t.Setenv("CONDUIT_AGENT_SIGNING_KEY", "c2VjcmV0LXNlZWQ=")
	t.Setenv("CONDUIT_SECRETS_KEY", "c2VjcmV0cy1rZXk=")
	t.Setenv("METRICS_TOKEN", "metrics-token-value")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	sum := c.Summary()
	for i := 0; i+1 < len(sum); i += 2 {
		fmt.Fprintf(&b, "%v=%v ", sum[i], sum[i+1])
	}
	out := b.String()
	for _, secret := range []string{"hunter2", "hunter3", "redispass", "c2VjcmV0LXNlZWQ=", "c2VjcmV0cy1rZXk=", "metrics-token-value"} {
		if strings.Contains(out, secret) {
			t.Errorf("summary shows %q: %s", secret, out)
		}
	}
	for _, want := range []string{"db:5432/conduit", "conduit_gateway_login", "agent_signing_key=set", "secrets_key=set", "metrics_token=set", "sslmode=require"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lacks %q: %s", want, out)
		}
	}
	if got := redactURL("::not a url"); got != "(not a URL)" {
		t.Errorf("unparsable URL shown as %q", got)
	}
}
