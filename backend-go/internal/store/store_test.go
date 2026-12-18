package store_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/frankandreas/family-planner/backend-go/internal/db"
	"github.com/frankandreas/family-planner/backend-go/internal/db/q"
	"github.com/frankandreas/family-planner/backend-go/internal/store"
)

func migrated(t *testing.T) *sql.DB {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open("sqlite:///" + filepath.Join(dir, "planner.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := db.Setup(conn, dir); err != nil {
		t.Fatal(err)
	}
	return conn
}

// A brand-new database: another request makes the row between this one's look and its insert. Python's test fakes that
// request in between; here the row is there first, and the insert must neither fail nor change it.
func TestTwoFirstRequestsAtOnceBothGetTheSettings(t *testing.T) {
	conn := migrated(t)
	if _, err := conn.Exec("INSERT INTO settings (id, family_color) VALUES (1, '#123456')"); err != nil {
		t.Fatal(err)
	}
	row, err := store.Settings(context.Background(), q.New(conn))
	if err != nil || row.FamilyColor != "#123456" {
		t.Errorf("Settings = %+v, %v; want the other request's row", row, err)
	}
}

func TestFirstUseMakesTheSettingsWithTheDefaultColour(t *testing.T) {
	queries := q.New(migrated(t))
	row, err := store.Settings(context.Background(), queries)
	if err != nil || row.ID != 1 || row.FamilyColor != "#7c3aed" || row.WallTheme.Valid {
		t.Errorf("Settings = %+v, %v", row, err)
	}
	again, err := store.Settings(context.Background(), queries)
	if err != nil || again != row {
		t.Errorf("a second look = %+v, %v", again, err)
	}
}

func TestWallTheme(t *testing.T) {
	for stored, want := range map[string]string{"pastel": "pastel", "light": "light", "aurora": "aurora", "neon": "aurora", "": "aurora"} {
		var row q.Setting
		if stored != "" {
			row.WallTheme = sql.NullString{String: stored, Valid: true}
		}
		if got := store.WallTheme(row); got != want {
			t.Errorf("WallTheme(%q) = %q, want %q", stored, got, want)
		}
	}
}

func TestInTxCommitsAndRollsBack(t *testing.T) {
	conn := migrated(t)
	ctx := context.Background()
	boom := errors.New("boom")
	err := store.InTx(ctx, conn, func(tx *q.Queries) error {
		if err := tx.EnsureSettings(ctx); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if _, err := q.New(conn).GetSettings(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("after the rollback: %v, want no row", err)
	}
	if err := store.InTx(ctx, conn, func(tx *q.Queries) error { return tx.EnsureSettings(ctx) }); err != nil {
		t.Fatal(err)
	}
	if row, err := q.New(conn).GetSettings(ctx); err != nil || row.FamilyColor != "#7c3aed" {
		t.Errorf("after the commit: %+v, %v", row, err)
	}
	// The context ended before the commit: ctx's error
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if err := store.InTx(ended, conn, func(tx *q.Queries) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("ended context: %v", err)
	}
}
