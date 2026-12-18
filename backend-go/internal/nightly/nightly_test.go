package nightly_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/family-planner/backend-go/internal/config"
	"github.com/frankandreas/family-planner/backend-go/internal/db"
	"github.com/frankandreas/family-planner/backend-go/internal/nightly"
)

// world is a migrated database and its data folder (DATA_DIR).
func world(t *testing.T) *sql.DB {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	t.Setenv("TZ", "")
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

func backups() []string {
	found, _ := filepath.Glob(filepath.Join(config.DataDir(), "backups", "planner-*.db"))
	for i := range found {
		found[i] = filepath.Base(found[i])
	}
	return found
}

func TestBackupIsAReadableCopy(t *testing.T) {
	conn := world(t)
	if _, err := conn.Exec("INSERT INTO people (hub_id, name, role, is_active) VALUES (1, 'Zoe', 'PARENT', 1)"); err != nil {
		t.Fatal(err)
	}
	path, err := nightly.Make(conn, "nightly")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(path) != filepath.Join(config.DataDir(), "backups") || !strings.HasPrefix(filepath.Base(path), "planner-nightly-") {
		t.Errorf("path = %s", path)
	}
	// planner-nightly-YYYYMMDD-HHMMSS-ffffff.db
	if !regexp.MustCompile(`^planner-nightly-\d{8}-\d{6}-\d{6}\.db$`).MatchString(filepath.Base(path)) {
		t.Errorf("name = %s", filepath.Base(path))
	}
	copied, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer copied.Close()
	var name string
	if err := copied.QueryRow("SELECT name FROM people").Scan(&name); err != nil || name != "Zoe" {
		t.Errorf("the copy has %q, %v", name, err)
	}
}

func TestBackupKeeps14(t *testing.T) {
	conn := world(t)
	for range 16 {
		if _, err := nightly.Make(conn, "nightly"); err != nil {
			t.Fatal(err)
		}
	}
	if err := nightly.Prune(nightly.Keep); err != nil {
		t.Fatal(err)
	}
	if got := backups(); len(got) != 14 || nightly.Keep != 14 {
		t.Errorf("%d backups kept, want 14", len(got))
	}
}

func TestPruneKeepsTheNewestAndTheOnesBeforeMigrations(t *testing.T) {
	conn := world(t)
	var made []string
	for range 4 {
		path, err := nightly.Make(conn, "nightly")
		if err != nil {
			t.Fatal(err)
		}
		made = append(made, path)
	}
	before, err := nightly.Make(conn, "before-migration")
	if err != nil {
		t.Fatal(err)
	}
	if err := nightly.Prune(2); err != nil {
		t.Fatal(err)
	}
	for i, path := range made {
		_, err := os.Stat(path)
		if kept := err == nil; kept != (i >= 2) {
			t.Errorf("nightly %d kept = %v", i, kept)
		}
	}
	if _, err := os.Stat(before); err != nil {
		t.Errorf("the backup before a migration was pruned: %v", err)
	}
	if err := nightly.Prune(0); err != nil {
		t.Fatal(err)
	}
	if got := backups(); len(got) != 1 || !strings.Contains(got[0], "before-migration") {
		t.Errorf("after Prune(0): %v", got)
	}
}

func TestLastNightlyDayFromTheNewestFile(t *testing.T) {
	conn := world(t)
	if _, ok := nightly.LastDay(); ok {
		t.Fatal("a day before any backup")
	}
	if _, err := nightly.Make(conn, "nightly"); err != nil {
		t.Fatal(err)
	}
	if _, err := nightly.Make(conn, "before-migration"); err != nil {
		t.Fatal(err)
	}
	day, ok := nightly.LastDay()
	if want := nightly.DayOf(time.Now().In(config.TZ())); !ok || day != want {
		t.Errorf("LastDay = %v, %v; want %v", day, ok, want)
	}
}

func TestTheNameIsInThePlannersZone(t *testing.T) {
	conn := world(t)
	t.Setenv("TZ", "Pacific/Kiritimati") // UTC+14: another day than UTC for much of it
	path, err := nightly.Make(conn, "nightly")
	if err != nil {
		t.Fatal(err)
	}
	stamp := strings.TrimPrefix(filepath.Base(path), "planner-nightly-")[:15]
	got, err := time.ParseInLocation("20060102-150405", stamp, config.TZ())
	if err != nil || time.Since(got).Abs() > time.Minute {
		t.Errorf("the name's time %s (%v) is not now in Kiritimati", stamp, err)
	}
}

func TestMakeLeavesNoFileWhenItFails(t *testing.T) {
	conn := world(t)
	conn.Close()
	if _, err := nightly.Make(conn, "nightly"); err == nil {
		t.Error("no error from a closed database")
	}
	if got := backups(); len(got) != 0 {
		t.Errorf("left %v", got)
	}
}
