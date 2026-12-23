// Command mint-dev-token makes a short-lived admin API key (cdk_) for one
// workspace and prints it once, as JSON, so scripts and CI can call the /v1 API
// as a workspace admin without a browser session: the joint Conduit and
// Tracebase test approves held calls with it.
//
//	CONDUIT_DEV=1 go run ./cmd/mint-dev-token -tenant acme
//	CONDUIT_DEV=1 go run ./cmd/mint-dev-token -tenant acme -scope write -ttl 15m
//
// It refuses to run unless CONDUIT_DEV=1, the same switch that marks a gateway
// as a local development one: a production database must never get keys from
// a command line. The key is an ordinary admin API key (Settings > API keys
// lists it, and revoking it works), recorded in the admin change log as made by
// mint-dev-token, and it expires on its own (default one hour).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/config"
	"github.com/samanx10/conduit/gateway/internal/store"
)

// mintActor is who the admin change log names for keys this command makes.
var mintActor = adminlog.Actor{ID: "mint-dev-token", Name: "mint-dev-token (local dev)"}

// The same shape the gateway accepts as a tenant id (Better Auth organization
// ids, and the slugs local stacks use such as acme).
var tenantPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// MaxTTL keeps a forgotten dev key from living for long.
const MaxTTL = 7 * 24 * time.Hour

var errNotDev = errors.New("mint-dev-token only runs on a development database: set CONDUIT_DEV=1 (never on a production one)")

func main() {
	if err := run(context.Background(), os.Args[1:], os.Getenv, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "mint-dev-token:", err)
		os.Exit(1)
	}
}

// Minted is what the command prints.
type Minted struct {
	Token     string    `json:"token"`
	ID        string    `json:"id"`
	Tenant    string    `json:"tenant"`
	Scope     string    `json:"scope"`
	ExpiresAt time.Time `json:"expires_at"`
}

func run(ctx context.Context, args []string, getenv func(string) string, out io.Writer) error {
	fs := flag.NewFlagSet("mint-dev-token", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	tenant := fs.String("tenant", "", "workspace (tenant id) the key belongs to")
	scope := fs.String("scope", string(auth.ScopeAdmin), "read, write or admin")
	ttl := fs.Duration("ttl", time.Hour, "how long the key lives (at most 168h)")
	name := fs.String("name", "dev token", "name shown in Settings > API keys")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(getenv("CONDUIT_DEV")) != "1" {
		return errNotDev
	}
	if !tenantPattern.MatchString(*tenant) {
		return fmt.Errorf("-tenant %q: give the workspace id (letters, digits, _ and -), as shown on Conduit's Overview", *tenant)
	}
	s := auth.APIKeyScope(*scope)
	if !s.Valid() {
		return fmt.Errorf("-scope %q: use read, write or admin", *scope)
	}
	if *ttl <= 0 || *ttl > MaxTTL {
		return fmt.Errorf("-ttl %s: use a duration between 1s and %s", *ttl, MaxTTL)
	}
	keyName := strings.TrimSpace(*name)
	if keyName == "" || len(keyName) > 80 {
		return errors.New("-name: 1 to 80 characters")
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if url := getenv("DATABASE_URL"); url != "" {
		cfg.DatabaseURL = url
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	st, err := store.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	defer st.Close()

	id, err := auth.NewAPIKeyID()
	if err != nil {
		return err
	}
	token, secret, last4, err := auth.NewAPIKey(id)
	if err != nil {
		return err
	}
	hash := auth.HashAPIKeySecret(secret)
	expires := time.Now().Add(*ttl).UTC().Truncate(time.Second)
	key, err := st.CreateAPIKey(ctx, *tenant, id, keyName, string(s), hash, last4, &expires, mintActor)
	if errors.Is(err, store.ErrConflict) {
		return fmt.Errorf("workspace %s already has %d API keys: revoke one first", *tenant, store.MaxAPIKeys)
	}
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(Minted{Token: token, ID: key.ID, Tenant: *tenant, Scope: string(s), ExpiresAt: expires})
}
