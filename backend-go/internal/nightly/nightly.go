// Package nightly makes the copies of the database (app/backup.py): every night and before a migration, kept in
// DATA_DIR/backups (the newest 14 nightly ones). VACUUM INTO writes a consistent copy while the app keeps running.
package nightly

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/frankandreas/family-planner/backend-go/internal/config"
)

// Keep is how many nightly copies stay.
const Keep = 14

// Folder is where the copies are.
func Folder() string { return filepath.Join(config.DataDir(), "backups") }

// Make writes a copy of the database to planner-<reason>-YYYYMMDD-HHMMSS-ffffff.db in the backups folder (the time is
// the planner's zone) and returns its path.
func Make(conn *sql.DB, reason string) (string, error) {
	return MakeIn(conn, config.DataDir(), reason)
}

// MakeIn is Make for the data folder given.
func MakeIn(conn *sql.DB, dataDir, reason string) (string, error) {
	folder := filepath.Join(dataDir, "backups")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return "", fmt.Errorf("backup: %w", err)
	}
	now := time.Now().In(config.TZ())
	name := fmt.Sprintf("planner-%s-%s-%06d.db", reason, now.Format("20060102-150405"), now.Nanosecond()/1000)
	path := filepath.Join(folder, name)
	if _, err := conn.ExecContext(context.Background(), "VACUUM INTO ?", path); err != nil {
		os.Remove(path) // whatever a failed copy left
		return "", fmt.Errorf("backup: %w", err)
	}
	slog.Info("Backup written", "name", name)
	return path, nil
}

// nightlyNames are the nightly copies' names, oldest first (the stamp sorts as time does).
func nightlyNames() []string {
	found, _ := filepath.Glob(filepath.Join(Folder(), "planner-nightly-*.db"))
	sort.Strings(found)
	return found
}

// Prune keeps the newest `keep` nightly copies; the ones made before migrations stay.
func Prune(keep int) error {
	names := nightlyNames()
	if keep > 0 {
		if len(names) <= keep {
			return nil
		}
		names = names[:len(names)-keep]
	}
	for _, path := range names {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("backup: %w", err)
		}
	}
	return nil
}

// Day is a calendar day, without a zone.
type Day struct {
	Year  int
	Month time.Month
	Day   int
}

// DayOf is the day of a moment in the zone it is in.
func DayOf(t time.Time) Day { return Day{t.Year(), t.Month(), t.Day()} }

// LastDay is the day of the newest nightly copy (from its name), so a restart doesn't make another one that day. ok is
// false when there is none.
func LastDay() (day Day, ok bool) {
	names := nightlyNames()
	if len(names) == 0 {
		return Day{}, false
	}
	stamp := strings.TrimPrefix(filepath.Base(names[len(names)-1]), "planner-nightly-")
	if len(stamp) < 8 {
		return Day{}, false
	}
	year, err1 := strconv.Atoi(stamp[:4])
	month, err2 := strconv.Atoi(stamp[4:6])
	d, err3 := strconv.Atoi(stamp[6:8])
	if err1 != nil || err2 != nil || err3 != nil {
		return Day{}, false
	}
	return Day{year, time.Month(month), d}, true
}

// Nightly is the night's backup: a copy, then the oldest ones go.
func Nightly(conn *sql.DB) error {
	if _, err := Make(conn, "nightly"); err != nil {
		return err
	}
	return Prune(Keep)
}
