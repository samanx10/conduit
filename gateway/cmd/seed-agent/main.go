// Command seed-agent creates a Conduit agent with grants for local development and
// prints its credentials once, as JSON, so another program can connect as it.
//
// It is the local stand-in for the Agents and Grants pages: Tracebase's joint
// stack uses it to make the "tracebase-demo" agent in the acme tenant.
//
//	go run ./cmd/seed-agent                                   # tracebase-demo in acme
//	go run ./cmd/seed-agent -name my-agent -grants search_documents,get_passage
//
// Re-running it re-issues the credentials by rotating the secret of the active
// agent with that name (a client secret is stored only as a hash and can't be
// shown again). The agent keeps its id, so the audit history and anything that
// links to it stay whole (audit XDX-11), and its grants are set to -grants.
// Never point it at a production database.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/config"
	"github.com/samanx10/conduit/gateway/internal/store"
)

const defaultGrants = "search_documents,get_passage,lookup_user,reset_password"

// seedActor is who the admin change log names for what this command does.
var seedActor = adminlog.Actor{ID: "seed-agent", Name: "seed-agent (local dev)"}

// Checked before touching the database, so a typo (or a shell-quoting slip in a
// script) fails with a message instead of half-seeding an agent.
var (
	tenantPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	toolPattern   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

// grantList splits -grants and checks each name's shape.
func grantList(raw string) ([]string, error) {
	var out []string
	for _, tool := range strings.Split(raw, ",") {
		tool = strings.TrimSpace(tool)
		if tool == "" {
			continue
		}
		if !toolPattern.MatchString(tool) {
			return nil, fmt.Errorf("-grants: %q is not a tool name", tool)
		}
		if !slices.Contains(out, tool) {
			out = append(out, tool)
		}
	}
	return out, nil
}

func main() {
	tenant := flag.String("tenant", "acme", "tenant the agent belongs to")
	name := flag.String("name", "tracebase-demo", "agent name; an active agent with this name gets a new secret")
	grants := flag.String("grants", defaultGrants, "comma-separated tools to grant")
	url := flag.String("url", "http://localhost:8001", "gateway URL to print for the client")
	samplePeople := flag.Bool("sample-people", false, "add the sample company's people and accounts if the tenant has none")
	flag.Parse()

	if !tenantPattern.MatchString(*tenant) {
		log.Fatalf("-tenant %q: give the workspace id shown on Conduit's Overview (letters, digits, _ and -)", *tenant)
	}
	wanted, err := grantList(*grants)
	if err != nil {
		log.Fatal(err)
	}

	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := store.New(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer st.Close()

	known, err := st.Tools(ctx, *tenant)
	if err != nil {
		log.Fatal(err)
	}
	for _, tool := range wanted {
		if !slices.ContainsFunc(known, func(t store.Tool) bool { return t.Name == tool }) {
			log.Fatalf("-grants: this gateway has no tool %q", tool)
		}
	}

	hasher, err := auth.NewSecretHasher(cfg.Agents.SecretPepper)
	if err != nil {
		log.Fatal(err)
	}
	clientID, secret, err := auth.NewClientCredentials()
	if err != nil {
		log.Fatal(err)
	}
	hash, alg, err := hasher.Hash(secret)
	if err != nil {
		log.Fatal(err)
	}
	granted := append([]string{}, wanted...)

	existing, err := st.Agents(ctx, *tenant)
	if err != nil {
		log.Fatal(err)
	}
	var agent store.Agent
	found := false
	for _, a := range existing {
		if a.Name == *name && a.RevokedAt == nil {
			agent, found = a, true
			break
		}
	}
	if found {
		// Rotate with no overlap: the old secret stops now, as revoking did.
		if agent, err = st.RotateSecret(ctx, *tenant, agent.ID, hash, alg, 0, seedActor); err != nil {
			log.Fatalf("rotate %s: %v", agent.ID, err)
		}
		if _, _, err := st.SetGrants(ctx, *tenant, agent.ID, granted, seedActor); err != nil {
			log.Fatalf("grants: %v", err)
		}
		fmt.Fprintf(os.Stderr, "rotated the secret of %q agent %s (same id and audit history)\n", *name, agent.ID)
		clientID = agent.ClientID
	} else {
		agent, err = st.CreateAgentWith(ctx, *tenant, store.NewAgent{
			Name: *name, ClientID: clientID, SecretHash: hash, SecretAlg: alg, Grants: granted, SamplePeople: *samplePeople,
		}, seedActor)
		if err != nil {
			log.Fatalf("create agent: %v", err)
		}
	}

	out := map[string]any{
		"url":           *url,
		"tenant":        *tenant,
		"agent_id":      agent.ID,
		"name":          agent.Name,
		"client_id":     clientID,
		"client_secret": secret,
		"grants":        granted,
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		log.Fatal(err)
	}
}
