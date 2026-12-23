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
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log"
	"os"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/samanx10/conduit/gateway/internal/config"
)

func main() {
	dir := flag.String("dir", "../db/migrations", "migrations directory")
	withLogins := flag.Bool("logins", false, "after the command, create or update the runtime logins from *_DB_PASSWORD")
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

	if command != "logins" {
		if err := goose.SetDialect("postgres"); err != nil {
			log.Fatal(err)
		}
		if err := goose.RunContext(ctx, command, db, *dir, flag.Args()[min(1, len(flag.Args())):]...); err != nil {
			fmt.Fprintf(os.Stderr, "goose %s: %v\n", command, err)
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
