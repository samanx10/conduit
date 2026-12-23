package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// runtimeLogin is one service's login: a LOGIN role that is a member of the
// group role migration 00100 grants to, and owns nothing.
type runtimeLogin struct {
	login, group, passwordEnv string
}

var runtimeLogins = []runtimeLogin{
	{"conduit_gateway_login", "conduit_gateway", "GATEWAY_DB_PASSWORD"},
	{"conduit_ingest_login", "conduit_ingest", "INGEST_DB_PASSWORD"},
	{"conduit_web_login", "conduit_web", "WEB_DB_PASSWORD"},
}

// ensureLogins creates (or re-passwords) each login whose password variable is
// set, makes it a member of its group, and re-applies the grants on Better
// Auth's tables, which Better Auth's CLI may have created after migration 00100
// ran. A login whose variable is unset is left alone, so production can manage
// some logins by hand. It runs as the owner: CREATEROLE is needed.
func ensureLogins(ctx context.Context, db *sql.DB, getenv func(string) string, logf func(string, ...any)) error {
	var migrated bool
	if err := db.QueryRowContext(ctx, `SELECT to_regrole('conduit_gateway') IS NOT NULL`).Scan(&migrated); err != nil {
		return err
	}
	if !migrated {
		return errors.New("the runtime roles do not exist: run `migrate up` first (migration 00100)")
	}
	for _, l := range runtimeLogins {
		password := getenv(l.passwordEnv)
		if password == "" {
			continue
		}
		if err := ensureLogin(ctx, db, l, password); err != nil {
			return fmt.Errorf("%s: %w", l.login, err)
		}
		logf("login %s ready (member of %s)", l.login, l.group)
	}
	if _, err := db.ExecContext(ctx, `SELECT grant_auth_tables()`); err != nil {
		return fmt.Errorf("grant Better Auth tables: %w", err)
	}
	return nil
}

func ensureLogin(ctx context.Context, db *sql.DB, l runtimeLogin, password string) error {
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, l.login).Scan(&exists); err != nil {
		return err
	}
	// Utility statements take no bind parameters, so the server quotes the
	// name and the password (format %I, %L) rather than this code.
	stmt := `SELECT format('ALTER ROLE %I LOGIN PASSWORD %L', $1::text, $2::text)`
	if !exists {
		stmt = `SELECT format('CREATE ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS INHERIT PASSWORD %L', $1::text, $2::text)`
	}
	var ddl string
	if err := db.QueryRowContext(ctx, stmt, l.login, password).Scan(&ddl); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		return err
	}
	var grant string
	if err := db.QueryRowContext(ctx, `SELECT format('GRANT %I TO %I', $1::text, $2::text)`, l.group, l.login).Scan(&grant); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, grant); err != nil {
		return err
	}
	// An existing role keeps its attributes. A login that can bypass the
	// guards is exactly what this split exists to prevent, so refuse it.
	var super, bypass, owner bool
	if err := db.QueryRowContext(ctx, `
		SELECT r.rolsuper, r.rolbypassrls,
			EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = 'public' AND pg_has_role(r.oid, c.relowner, 'MEMBER'))
		FROM pg_roles r WHERE r.rolname = $1`, l.login).Scan(&super, &bypass, &owner); err != nil {
		return err
	}
	if super || bypass || owner {
		return errors.New("is a superuser, bypasses RLS or owns tables: recreate it as a plain login")
	}
	return nil
}
