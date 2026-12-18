package db

import (
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Backup writes a consistent copy of the database of url (a sqlite:/// URL, as Open takes) to dest, or to out when dest
// is "-": SQLite's VACUUM INTO, which reads one snapshot while the server may go on writing (the update script's backup).
// The database is opened read-only and must exist; the copy is made beside dest (in the temporary folder for "-") first,
// so dest is either the whole copy or untouched.
func Backup(url, dest string, out io.Writer) error {
	path, err := file(url)
	if err != nil || path == ":memory:" {
		return fmt.Errorf("backup: DATABASE_URL %q is not a sqlite:/// URL of a file", url)
	}
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	dir := os.TempDir()
	if dest != "-" {
		dir = filepath.Dir(dest)
	}
	tmp, err := os.MkdirTemp(dir, ".planner-backup-")
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	defer os.RemoveAll(tmp)
	copyPath := filepath.Join(tmp, "planner.db")

	conn, err := sql.Open("sqlite3", "file:"+path+"?mode=ro&_busy_timeout=5000")
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	defer conn.Close()
	if _, err := conn.Exec("VACUUM INTO ?", copyPath); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	if err := quickCheck(copyPath); err != nil {
		return fmt.Errorf("backup: the copy is damaged: %w", err)
	}
	if dest != "-" {
		if err := os.Rename(copyPath, dest); err != nil {
			return fmt.Errorf("backup: %w", err)
		}
		return nil
	}
	f, err := os.Open(copyPath)
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	defer f.Close()
	if _, err := io.Copy(out, f); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	return nil
}

// quickCheck runs PRAGMA quick_check on the database file at path, so a damaged database never becomes the "good" backup.
func quickCheck(path string) error {
	conn, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		return err
	}
	defer conn.Close()
	var found string
	if err := conn.QueryRow("PRAGMA quick_check(1)").Scan(&found); err != nil {
		return err
	}
	if found != "ok" {
		return fmt.Errorf("%s", found)
	}
	return nil
}
