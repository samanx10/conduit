// Command migrate applies db/migrations with goose, as the schema owner.
//
// goose runs as a library rather than the published CLI so the repo needs no
// globally installed binary and the module does not pull in a driver for every
// database goose supports. db/migrations stays the single schema owner: the
// gateway and the Python worker both read tables, neither creates them.
//
// It connects with MIGRATE_DATABASE_URL (the owner), falling back to
// DATABASE_URL. The services themselves connect as runtime logins that own
// nothing (migration 00100); `logins` creates or updates those from
// GATEWAY_DB_PASSWORD, INGEST_DB_PASSWORD and WEB_DB_PASSWORD, and -logins
// does the same after the goose command succeeds.
//
//	go run ./cmd/migrate up
//	go run ./cmd/migrate -logins up
//	go run ./cmd/migrate logins
//	go run ./cmd/migrate status
//	go run ./cmd/migrate down
//	go run ./cmd/migrate prune-audit
//
// prune-audit deletes, for every workspace that set an audit retention
// (Settings, owner only), the audit rows older than it, and records each run
// in audit_prunes. It must run as the owner: the runtime logins can't delete
// audit rows, and the append-only trigger lets a delete through only inside
// the prune's own transactions. Run it from cron or a scheduled job, daily.
//
//	go run ./cmd/migrate set-default-space leaf-ir-768
//	go run ./cmd/migrate -default-space leaf-ir-768 up   (or EMBEDDING_DEFAULT_SPACE)
//
// set-default-space (and -default-space after a goose command) sets the
// embedding space new workspaces get; existing ones stay where their vectors
// are (space.go).
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/samanx10/conduit/gateway/internal/audit"
	"github.com/samanx10/conduit/gateway/internal/config"
)

func main() {
	dir := flag.String("dir", "../db/migrations", "migrations directory")
	withLogins := flag.Bool("logins", false, "after the command, create or update the runtime logins from *_DB_PASSWORD")
	defaultSpace := flag.String("default-space", os.Getenv("EMBEDDING_DEFAULT_SPACE"),
		"after the command, make this embedding space the default for new workspaces (EMBEDDING_DEFAULT_SPACE)")
	flag.Parse()

	command := flag.Arg(0)
	if command == "" {
		command = "up"
	}

	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}

	db, err := sql.Open("pgx", cfg.MigrateDatabaseURL)
	if err != nil {
		log.Fatalf("open database: %v", err)
	}
	defer db.Close()
	ctx := context.Background()

	if command == "prune-audit" {
		if err := pruneAudit(ctx, cfg.MigrateDatabaseURL); err != nil {
			fmt.Fprintf(os.Stderr, "prune-audit: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if command == "set-default-space" {
		if flag.Arg(1) == "" {
			log.Fatal("usage: migrate set-default-space <space name>")
		}
		if err := setDefaultSpace(ctx, db, flag.Arg(1), log.Printf); err != nil {
			fmt.Fprintf(os.Stderr, "set-default-space: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if command != "logins" {
		if err := goose.SetDialect("postgres"); err != nil {
			log.Fatal(err)
		}
		if err := goose.RunContext(ctx, command, db, *dir, flag.Args()[min(1, len(flag.Args())):]...); err != nil {
			fmt.Fprintf(os.Stderr, "goose %s: %v\n", command, err)
			os.Exit(1)
		}
	}
	// Only after an `up`: a down or reset may have removed embedding_spaces.
	if *defaultSpace != "" && (command == "up" || command == "up-by-one" || command == "up-to") {
		if err := setDefaultSpace(ctx, db, *defaultSpace, log.Printf); err != nil {
			fmt.Fprintf(os.Stderr, "default-space: %v\n", err)
			os.Exit(1)
		}
	}
	if command == "logins" || *withLogins {
		if err := ensureLogins(ctx, db, os.Getenv, log.Printf); err != nil {
			fmt.Fprintf(os.Stderr, "logins: %v\n", err)
			os.Exit(1)
		}
	}
}

func pruneAudit(ctx context.Context, url string) error {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	results, err := audit.PruneAll(ctx, pool, time.Now())
	for _, r := range results {
		log.Printf("pruned %s: %d audit rows older than %s (%d days)", r.Tenant, r.Deleted, r.Cutoff.Format(time.RFC3339), r.Days)
	}
	if err == nil && len(results) == 0 {
		log.Printf("no workspace has an audit retention set; nothing to prune")
	}
	return err
}
