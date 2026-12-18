package db_test

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/frankandreas/family-planner/backend-go/internal/db"
)

// withData is a migrated database in a data folder, with a person called Lena; it returns the DATABASE_URL and the file.
// The connection is closed: the server is stopped for a restore.
func withData(t *testing.T) (databaseURL, path string) {
	t.Helper()
	conn, dir := migrated(t)
	exec(t, conn, "INSERT INTO people (id, hub_id, name, role, is_active) VALUES (1, 1, 'Lena', 'CHILD', 1)")
	conn.Close()
	return url(dir), filepath.Join(dir, "data", "planner.db")
}

// nameIn reads the person's name from the database file, read-only.
func nameIn(t *testing.T, path string) string {
	t.Helper()
	conn, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var name string
	if err := conn.QueryRow("SELECT name FROM people").Scan(&name); err != nil {
		t.Fatal(err)
	}
	return name
}

func inode(t *testing.T, path string) uint64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t).Ino
}

// backedUp is a database with Lena, her backup, and then her name changed to Mia.
func backedUp(t *testing.T) (databaseURL, path string, backup []byte) {
	t.Helper()
	databaseURL, path = withData(t)
	var buf bytes.Buffer
	if err := db.Backup(databaseURL, "-", &buf); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Open(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	exec(t, conn, "UPDATE people SET name = 'Mia'")
	return databaseURL, path, buf.Bytes()
}

func TestBackupToAFileHasTheSameRows(t *testing.T) {
	databaseURL, _ := withData(t)
	out := filepath.Join(t.TempDir(), "backup.db")
	if err := db.Backup(databaseURL, out, nil); err != nil {
		t.Fatal(err)
	}
	if name := nameIn(t, out); name != "Lena" {
		t.Errorf("the backup has %q", name)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(out), ".planner-backup-*")); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestBackupToStdoutIsAWholeSQLiteFileAndLeavesTheDatabaseAlone(t *testing.T) {
	databaseURL, path := withData(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := db.Backup(databaseURL, "-", &buf); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(buf.Bytes(), []byte("SQLite format 3\x00")) {
		t.Fatalf("not an SQLite file: %q", buf.Bytes()[:min(16, buf.Len())])
	}
	copyPath := filepath.Join(t.TempDir(), "from-stdout.db")
	if err := os.WriteFile(copyPath, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if name := nameIn(t, copyPath); name != "Lena" {
		t.Errorf("the backup has %q", name)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
		t.Errorf("the database changed: %v", err)
	}
}

func TestBackupOfAMissingDatabaseFailsAndCreatesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "none.db")
	var buf bytes.Buffer
	if err := db.Backup("sqlite:///"+path, "-", &buf); err == nil {
		t.Error("no error")
	}
	if buf.Len() != 0 {
		t.Errorf("wrote %d bytes", buf.Len())
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("the backup made the database")
	}
	for _, bad := range []string{"", "postgresql://x/y", "sqlite:///:memory:"} {
		if err := db.Backup(bad, "-", &buf); err == nil {
			t.Errorf("Backup(%q) succeeded", bad)
		}
	}
}

func TestRestorePutsABackupBackIntoTheSameFile(t *testing.T) {
	databaseURL, path, backup := backedUp(t)
	before := inode(t, path)
	if err := db.Restore(databaseURL, "-", bytes.NewReader(backup)); err != nil {
		t.Fatal(err)
	}
	if name := nameIn(t, path); name != "Lena" {
		t.Errorf("the person is %q", name)
	}
	if after := inode(t, path); after != before {
		t.Errorf("inode %d, was %d: the file must keep its owner", after, before)
	}
}

func TestRestoreFromAFileLeavesTheFileAlone(t *testing.T) {
	databaseURL, path, backup := backedUp(t)
	src := filepath.Join(t.TempDir(), "backup.db")
	if err := os.WriteFile(src, backup, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := db.Restore(databaseURL, src, nil); err != nil {
		t.Fatal(err)
	}
	if name := nameIn(t, path); name != "Lena" {
		t.Errorf("the person is %q", name)
	}
	if after, err := os.ReadFile(src); err != nil || !bytes.Equal(after, backup) {
		t.Errorf("the backup changed: %v", err)
	}
	if err := db.Restore(databaseURL, src+".none", nil); err == nil {
		t.Error("a missing backup was restored")
	}
}

// databaseWith is the file of an SQLite database made by these statements.
func databaseWith(t *testing.T, statements ...string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "other.db")
	conn, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range statements {
		exec(t, conn, s)
	}
	conn.Close()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

// plannerAt is the planner's database (its schema, one person) at the version given.
func plannerAt(t *testing.T, version string) []byte {
	t.Helper()
	conn, _ := migrated(t)
	exec(t, conn, "INSERT INTO people (id, hub_id, name, role, is_active) VALUES (1, 1, 'Other', 'CHILD', 1)")
	exec(t, conn, "UPDATE alembic_version SET version_num = ?", version)
	out := filepath.Join(t.TempDir(), "at.db")
	exec(t, conn, "VACUUM INTO ?", out)
	content, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func TestRestoreRefusesAForeignOrNewerDatabase(t *testing.T) {
	databaseURL, path, backup := backedUp(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]byte{
		"empty":         nil,
		"text":          []byte("not a database at all, but longer than the magic number"),
		"cut off":       backup[:len(backup)/2],
		"no tables":     databaseWith(t, "CREATE TABLE other (id INTEGER)"),
		"no version":    databaseWith(t, "CREATE TABLE people (id INTEGER)", "CREATE TABLE sources (id INTEGER)"),
		"another app's": databaseWith(t, "CREATE TABLE alembic_version (version_num VARCHAR(32) NOT NULL)", "INSERT INTO alembic_version VALUES ('0003')", "CREATE TABLE things (id INTEGER)"),
		"newer":         plannerAt(t, "0004"),
		"older":         plannerAt(t, "0001"),
	}
	for name, content := range cases {
		err := db.Restore(databaseURL, "-", bytes.NewReader(content))
		if err == nil {
			t.Errorf("%s: no error", name)
		}
		if name == "newer" && err != nil && !strings.Contains(err.Error(), "0004") {
			t.Errorf("%s: %v", name, err)
		}
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
			t.Errorf("%s: the database changed (%v)", name, err)
		}
	}
	if name := nameIn(t, path); name != "Mia" {
		t.Errorf("the person is %q", name)
	}
}

// A backup made before the switch (Python's, at 0002) can be restored: the next start moves it on like any other
func TestRestoreTakesABackupAt0002(t *testing.T) {
	databaseURL, path, _ := backedUp(t)
	if err := db.Restore(databaseURL, "-", bytes.NewReader(plannerAt(t, "0002"))); err != nil {
		t.Fatal(err)
	}
	if name := nameIn(t, path); name != "Other" {
		t.Errorf("the person is %q", name)
	}
}

func TestRestoreReplacesADamagedDatabaseAndKeepsACopy(t *testing.T) {
	databaseURL, path, backup := backedUp(t)
	// Only the file is left, as after a disk fault
	if err := os.WriteFile(path, bytes.Repeat([]byte("garbage "), 1024), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		os.Remove(path + suffix)
	}
	if err := db.Restore(databaseURL, "-", bytes.NewReader(backup)); err != nil {
		t.Fatal(err)
	}
	if name := nameIn(t, path); name != "Lena" {
		t.Errorf("the person is %q", name)
	}
	kept, _ := filepath.Glob(path + ".damaged-*")
	if len(kept) != 1 {
		t.Fatalf("copies of the damaged database: %v", kept)
	}
	if content, err := os.ReadFile(kept[0]); err != nil || !bytes.HasPrefix(content, []byte("garbage ")) {
		t.Errorf("the kept copy is not the damaged file (%v)", err)
	}
}
