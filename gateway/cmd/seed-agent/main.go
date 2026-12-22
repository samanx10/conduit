// Command seed-agent creates a Conduit agent with grants for local development and
// prints its credentials once, as JSON, so another program can connect as it.
//
// It is the local stand-in for the Agents and Grants pages: Tracebase's joint
// stack uses it to make the "tracebase-demo" agent in the acme tenant.
//
//	go run ./cmd/seed-agent                                   # tracebase-demo in acme
//	go run ./cmd/seed-agent -name my-agent -grants search_documents,get_passage
//
// Re-running it re-issues the credentials: the agent's earlier versions with the
// same name are revoked first, because a client secret is stored only as a hash
// and can't be shown again. Never point it at a production database.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/config"
	"github.com/samanx10/conduit/gateway/internal/store"
)

const defaultGrants = "search_documents,get_passage,lookup_user,reset_password"

func main() {
	tenant := flag.String("tenant", "acme", "tenant the agent belongs to")
	name := flag.String("name", "tracebase-demo", "agent name; earlier agents with this name are revoked")
	grants := flag.String("grants", defaultGrants, "comma-separated tools to grant")
	url := flag.String("url", "http://localhost:8001", "gateway URL to print for the client")
	flag.Parse()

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

	existing, err := st.Agents(ctx, *tenant)
	if err != nil {
		log.Fatal(err)
	}
	for _, a := range existing {
		if a.Name == *name && a.RevokedAt == nil {
			if _, err := st.RevokeAgent(ctx, *tenant, a.ID); err != nil {
				log.Fatalf("revoke %s: %v", a.ID, err)
			}
			fmt.Fprintf(os.Stderr, "revoked earlier %q agent %s\n", *name, a.ID)
		}
	}

	clientID, secret, err := auth.NewClientCredentials()
	if err != nil {
		log.Fatal(err)
	}
	hash, err := auth.HashSecret(secret)
	if err != nil {
		log.Fatal(err)
	}
	agent, err := st.CreateAgent(ctx, *tenant, *name, clientID, hash, "seed-agent")
	if err != nil {
		log.Fatalf("create agent: %v", err)
	}
	granted := []string{}
	for _, tool := range strings.Split(*grants, ",") {
		tool = strings.TrimSpace(tool)
		if tool == "" {
			continue
		}
		if _, err := st.CreateGrant(ctx, *tenant, agent.ID, tool, "seed-agent"); err != nil {
			log.Fatalf("grant %s: %v", tool, err)
		}
		granted = append(granted, tool)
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
