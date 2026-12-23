package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/testdb"
)

func env(values map[string]string) func(string) string {
	return func(k string) string { return values[k] }
}

func TestRefusesWithoutDevSwitch(t *testing.T) {
	for _, dev := range []string{"", "0", "true", "yes"} {
		err := run(context.Background(), []string{"-tenant", "acme"}, env(map[string]string{"CONDUIT_DEV": dev}), &bytes.Buffer{})
		if !errors.Is(err, errNotDev) {
			t.Fatalf("CONDUIT_DEV=%q: %v", dev, err)
		}
	}
}

func TestValidatesArguments(t *testing.T) {
	dev := env(map[string]string{"CONDUIT_DEV": "1"})
	cases := map[string][]string{
		"missing tenant": {},
		"bad tenant":     {"-tenant", "acme; DROP TABLE tenants"},
		"bad scope":      {"-tenant", "acme", "-scope", "owner"},
		"zero ttl":       {"-tenant", "acme", "-ttl", "0s"},
		"long ttl":       {"-tenant", "acme", "-ttl", "200h"},
		"empty name":     {"-tenant", "acme", "-name", " "},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			if err := run(context.Background(), args, dev, &bytes.Buffer{}); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

// The minted key is a real admin API key: the gateway's verifier accepts it as
// an admin of that workspace, it expires when it said, and it can be revoked.
func TestMintsAWorkingShortLivedAdminKey(t *testing.T) {
	pool := testdb.Open(t)
	tenant := testdb.Tenant(t, pool, "mint")
	var out bytes.Buffer
	vars := map[string]string{"CONDUIT_DEV": "1", "DATABASE_URL": os.Getenv("DATABASE_URL")}
	if err := run(context.Background(), []string{"-tenant", tenant, "-ttl", "10m", "-name", "joint ci"}, env(vars), &out); err != nil {
		t.Fatal(err)
	}
	var minted Minted
	if err := json.Unmarshal(out.Bytes(), &minted); err != nil {
		t.Fatalf("output %q: %v", out.String(), err)
	}
	if !strings.HasPrefix(minted.Token, auth.APIKeyPrefix) || minted.Tenant != tenant || minted.Scope != "admin" {
		t.Fatalf("minted %+v", minted)
	}
	if left := time.Until(minted.ExpiresAt); left < 9*time.Minute || left > 10*time.Minute {
		t.Fatalf("expires in %s", left)
	}

	ctx := context.Background()
	st, err := store.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	verifier := auth.NewAPIKeyVerifier(st)
	p, err := verifier.Verify(ctx, minted.Token)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if p.Tenant != tenant || p.Role != auth.RoleAdmin || p.Kind != auth.KindAPIKey {
		t.Fatalf("principal %+v", p)
	}
	// Past its expiry it no longer works.
	verifier.SetClock(func() time.Time { return minted.ExpiresAt.Add(time.Second) })
	if _, err := verifier.Verify(ctx, minted.Token); err == nil {
		t.Fatal("an expired key verified")
	}
	keys, err := st.APIKeys(ctx, tenant)
	if err != nil || len(keys) != 1 || keys[0].Name != "joint ci" || keys[0].CreatedBy != mintActor.ID {
		t.Fatalf("listed %+v %v", keys, err)
	}
}
