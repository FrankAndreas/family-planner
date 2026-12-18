// Package store is what the routes and the sync share on top of the typed queries: a transaction around them, and the
// settings row (app/settings_store.py).
package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/frankandreas/family-planner/backend-go/internal/config"
	"github.com/frankandreas/family-planner/backend-go/internal/db/q"
)

// InTx runs fn in a transaction: committed when fn returns nil, rolled back when it returns an error or panics (the
// panic goes on). There is one database connection: inside fn use the tx, never the *sql.DB, which would wait for the
// connection the transaction holds. And nothing slow inside (bcrypt, pictures, HTTP, files). When ctx ends before the
// commit, the error is ctx's.
func InTx(ctx context.Context, conn *sql.DB, fn func(tx *q.Queries) error) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			_ = tx.Rollback()
		}
	}()
	if err := fn(q.New(tx)); err != nil {
		return err
	}
	done = true
	err = tx.Commit()
	if errors.Is(err, sql.ErrTxDone) && ctx.Err() != nil {
		// database/sql has rolled back already because ctx ended, and says only that the transaction is over
		return ctx.Err()
	}
	return err
}

// Settings is the single settings row, made on first use. On a brand-new database two first requests can both want to
// make it; the insert leaves a row that is there as it is, and both take that one.
func Settings(ctx context.Context, queries *q.Queries) (q.Setting, error) {
	if err := queries.EnsureSettings(ctx); err != nil {
		return q.Setting{}, err
	}
	return queries.GetSettings(ctx)
}

// WallTheme is the wall's theme: the one a parent picked, or the default (also for one this planner no longer knows).
func WallTheme(row q.Setting) string {
	if row.WallTheme.Valid && slices.Contains(config.Themes, row.WallTheme.String) {
		return row.WallTheme.String
	}
	return config.DefaultTheme
}
