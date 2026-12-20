// Command migrate applies db/migrations with goose.
//
// goose runs as a library rather than the published CLI so the repo needs no
// globally installed binary and the module does not pull in a driver for every
// database goose supports. db/migrations stays the single schema owner: the
// gateway and the Python worker both read tables, neither creates them.
//
//	go run ./cmd/migrate up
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
	flag.Parse()

	command := flag.Arg(0)
	if command == "" {
		command = "up"
	}

	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}

	db, err := sql.Open("pgx", cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("open database: %v", err)
	}
	defer db.Close()

	if err := goose.SetDialect("postgres"); err != nil {
		log.Fatal(err)
	}
	if err := goose.RunContext(context.Background(), command, db, *dir, flag.Args()[min(1, len(flag.Args())):]...); err != nil {
		fmt.Fprintf(os.Stderr, "goose %s: %v\n", command, err)
		os.Exit(1)
	}
}
