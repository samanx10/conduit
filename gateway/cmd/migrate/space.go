package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// setDefaultSpace makes name the embedding space new workspaces get
// (settings.default_space, ADR-009). It is not a goose migration because the
// right default depends on the deployment: leaf-ir-768 where the embedder
// sidecar runs (compose), hashing-v1 for a zero-dependency install and the
// unit tests.
//
// Workspaces that follow the default and already exist are pinned to the old
// one in the same transaction: their vectors are in the old space, and moving
// them is a re-embed (python -m ingest.reembed --all-tenants --space <name>),
// not a flag. So changing the default never empties anyone's vector search.
func setDefaultSpace(ctx context.Context, db *sql.DB, name string, logf func(string, ...any)) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit

	var id int16
	err = tx.QueryRowContext(ctx, `SELECT id FROM embedding_spaces WHERE name = $1`, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("no embedding space named %q (see embedding_spaces)", name)
	}
	if err != nil {
		return err
	}
	var old int16
	var oldName string
	if err := tx.QueryRowContext(ctx, `
		SELECT s.default_space, e.name FROM settings s JOIN embedding_spaces e ON e.id = s.default_space
		FOR UPDATE OF s`).Scan(&old, &oldName); err != nil {
		return err
	}
	if old == id {
		logf("default embedding space is already %s", name)
		return tx.Commit()
	}
	res, err := tx.ExecContext(ctx, `UPDATE tenants SET embedding_space = $1 WHERE embedding_space IS NULL`, old)
	if err != nil {
		return err
	}
	pinned, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx, `UPDATE settings SET default_space = $1, updated_at = now()`, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	logf("default embedding space: %s (was %s)", name, oldName)
	if pinned > 0 {
		logf("%d existing workspace(s) stay on %s; move them with: python -m ingest.reembed --all-tenants --space %s", pinned, oldName, name)
	}
	return nil
}
