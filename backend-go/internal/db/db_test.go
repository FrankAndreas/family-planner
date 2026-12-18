package db_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/frankandreas/family-planner/backend-go/internal/db"
	"github.com/frankandreas/family-planner/backend-go/internal/db/q"
)

func url(dir string) string { return "sqlite:///" + filepath.Join(dir, "data", "planner.db") }

// opened is an empty database in a folder that does not exist yet; its data folder is the second value.
func opened(t *testing.T) (*sql.DB, string) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(url(dir))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn, dir
}

// migrated is a database after db.Setup, and its data folder.
func migrated(t *testing.T) (*sql.DB, string) {
	t.Helper()
	conn, dir := opened(t)
	if err := db.Setup(conn, dir); err != nil {
		t.Fatal(err)
	}
	return conn, dir
}

func exec(t *testing.T, conn *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func count(t *testing.T, conn *sql.DB, table string) (n int) {
	t.Helper()
	if err := conn.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// backups are the names in the data folder's backups folder.
func backups(dir string) []string {
	found, _ := filepath.Glob(filepath.Join(dir, "backups", "planner-*.db"))
	for i := range found {
		found[i] = filepath.Base(found[i])
	}
	sort.Strings(found)
	return found
}

// normalised is the schema in the format of testdata/schema-0002.sql: "type|name|tbl_name|sql" per row of sqlite_master
// (no sqlite_% internals), sorted by type and name, whitespace collapsed, then the version.
func normalised(t *testing.T, conn *sql.DB) string {
	t.Helper()
	rows, err := conn.Query(`SELECT type, name, tbl_name, sql FROM sqlite_master
		WHERE name NOT LIKE 'sqlite\_%' ESCAPE '\' AND sql IS NOT NULL`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type row struct{ typ, name, line string }
	var all []row
	for rows.Next() {
		var typ, name, tbl, stmt string
		if err := rows.Scan(&typ, &name, &tbl, &stmt); err != nil {
			t.Fatal(err)
		}
		all = append(all, row{typ, name, typ + "|" + name + "|" + tbl + "|" + strings.Join(strings.Fields(stmt), " ")})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].typ != all[j].typ {
			return all[i].typ < all[j].typ
		}
		return all[i].name < all[j].name
	})
	var out strings.Builder
	for _, r := range all {
		out.WriteString(r.line + "\n")
	}
	var version string
	if err := conn.QueryRow("SELECT version_num FROM alembic_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	return out.String() + "alembic_version|" + version + "\n"
}

func tables(t *testing.T, conn *sql.DB) []string {
	t.Helper()
	rows, err := conn.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	return names
}

func version(t *testing.T, conn *sql.DB) string {
	t.Helper()
	var v string
	if err := conn.QueryRow("SELECT version_num FROM alembic_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// at0002 is a database as Python at 0002 leaves it (made from testdata/schema-0002.sql, which Python dumped), with an
// invented person, source, calendar, series and settings row, and what the sync has stored: a feed's hash and a ctag.
func at0002(t *testing.T) (*sql.DB, string) {
	t.Helper()
	conn, dir := opened(t)
	content, err := os.ReadFile("testdata/schema-0002.sql")
	if err != nil {
		t.Fatal(err)
	}
	var indexes []string
	for _, line := range strings.Split(strings.TrimSpace(string(content)), "\n") {
		parts := strings.SplitN(line, "|", 4)
		switch {
		case parts[0] == "alembic_version":
			exec(t, conn, "INSERT INTO alembic_version (version_num) VALUES (?)", parts[1])
		case parts[0] == "index":
			indexes = append(indexes, parts[3]) // after the tables
		default:
			exec(t, conn, parts[3])
		}
	}
	for _, statement := range indexes {
		exec(t, conn, statement)
	}
	exec(t, conn, `INSERT INTO people (id, hub_id, name, role, color, language, is_active, theme)
		VALUES (1, 7, 'Zoe', 'PARENT', '#336699', 'de', 1, 'light')`)
	exec(t, conn, `INSERT INTO sources (id, kind, name, credential, base_url, content_hash, last_success_at)
		VALUES (1, 'google_ical', 'Zoe', 'v1:invented', NULL, 'abc123', '2026-12-01 08:00:00.000000')`)
	exec(t, conn, `INSERT INTO sources (id, kind, name, credential, base_url, content_hash, last_error, last_error_at)
		VALUES (2, 'icloud_caldav', 'Haus', 'v1:invented2', 'https://p01-caldav.example.org/123/', NULL, 'source_auth', '2026-12-02 09:00:00.500000')`)
	exec(t, conn, `INSERT INTO calendars (id, source_id, remote_id, name, ctag, person_id, color, visible, enabled)
		VALUES (1, 1, 'ics', 'Zoe', NULL, 1, '#ff0000', 1, 1)`)
	exec(t, conn, `INSERT INTO calendars (id, source_id, remote_id, name, ctag, person_id, color, visible, enabled)
		VALUES (2, 2, '/123/calendars/home/', 'Home', 'ctag-42', NULL, NULL, 0, 1)`)
	exec(t, conn, `INSERT INTO series (id, calendar_id, uid, ics, first_start, last_end, href, etag)
		VALUES (1, 1, 'event-1@example.org', 'BEGIN:VCALENDAR', '2026-12-24 17:00:00.000000', NULL, NULL, NULL)`)
	exec(t, conn, `INSERT INTO series (id, calendar_id, uid, ics, first_start, last_end, href, etag)
		VALUES (2, 2, 'event-2@example.org', 'BEGIN:VCALENDAR', '2026-12-25 10:00:00.000000', '2026-12-25 11:00:00.000000', '/x.ics', 'e1')`)
	exec(t, conn, "INSERT INTO settings (id, family_color, wall_theme) VALUES (1, '#123456', 'pastel')")
	return conn, dir
}

func TestFreshDatabaseHasExactlyTheTables(t *testing.T) {
	conn, _ := migrated(t)
	want := []string{"alembic_version", "calendars", "people", "series", "settings", "sources"}
	if got := tables(t, conn); !reflect.DeepEqual(got, want) {
		t.Errorf("tables = %v, want %v", got, want)
	}
	if got := version(t, conn); got != "0003" || db.Head != "0003" {
		t.Errorf("version = %q, Head = %q, want 0003", got, db.Head)
	}
}

func TestSetupIsIdempotent(t *testing.T) {
	conn, dir := migrated(t)
	exec(t, conn, "INSERT INTO settings (id, family_color) VALUES (1, '#112233')")
	if err := db.Setup(conn, dir); err != nil { // a second start must not fail
		t.Fatal(err)
	}
	if n := count(t, conn, "settings"); n != 1 {
		t.Errorf("settings = %d after the second Setup, want 1", n)
	}
}

// The columns of the tables are those of the typed queries' structs (sqlc made them from schema.sql): catches a schema
// that changed without its queries
func TestSchemaMatchesTheQueryModels(t *testing.T) {
	conn, _ := migrated(t)
	models := map[string]any{
		"people": q.Person{}, "sources": q.Source{}, "calendars": q.Calendar{}, "series": q.Series{},
		"settings": q.Setting{},
	}
	for table, model := range models {
		var want []string
		rows, err := conn.Query("SELECT name FROM pragma_table_info(?)", table)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			want = append(want, name)
		}
		rows.Close()
		var got []string
		typ := reflect.TypeOf(model)
		for i := range typ.NumField() {
			got = append(got, typ.Field(i).Tag.Get("db"))
		}
		sort.Strings(want)
		sort.Strings(got)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: columns %v, models %v", table, want, got)
		}
	}
}

func TestConstraintsAreNamed(t *testing.T) {
	conn, _ := migrated(t)
	rows, err := conn.Query("SELECT name, sql FROM sqlite_master WHERE type = 'table' AND sql IS NOT NULL")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	unnamed := regexp.MustCompile(`(?:^|[^\w ]\s*|,\s*)UNIQUE\s*\(`)
	for rows.Next() {
		var name, stmt string
		if err := rows.Scan(&name, &stmt); err != nil {
			t.Fatal(err)
		}
		if unnamed.MatchString(stmt) {
			t.Errorf("%s has an unnamed UNIQUE constraint: %s", name, stmt)
		}
	}
}

func TestDeletingASourceDeletesItsCalendarsAndSeries(t *testing.T) {
	conn, _ := migrated(t)
	exec(t, conn, "INSERT INTO sources (id, kind, name, credential) VALUES (1, 'google_ical', 'Mama', 'v1:x')")
	exec(t, conn, "INSERT INTO calendars (id, source_id, remote_id, name, visible, enabled) VALUES (1, 1, 'ics', 'Mama', 1, 1)")
	exec(t, conn, "INSERT INTO series (calendar_id, uid, ics, first_start) VALUES (1, 'a', '', '2026-11-05 09:00:00.000000')")
	exec(t, conn, "DELETE FROM sources WHERE id = 1")
	if c, s := count(t, conn, "calendars"), count(t, conn, "series"); c != 0 || s != 0 {
		t.Errorf("calendars = %d, series = %d, want none", c, s)
	}
}

func TestDeletingAPersonKeepsTheirCalendars(t *testing.T) {
	conn, _ := at0002(t)
	exec(t, conn, "DELETE FROM people WHERE id = 1")
	var person sql.NullInt64
	if err := conn.QueryRow("SELECT person_id FROM calendars WHERE id = 1").Scan(&person); err != nil || person.Valid {
		t.Errorf("person_id = %v, %v; want NULL", person, err)
	}
}

func TestWalMode(t *testing.T) {
	conn, _ := migrated(t)
	var mode string
	if err := conn.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("journal_mode = %q, %v; want wal", mode, err)
	}
	var fk int
	if err := conn.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Errorf("foreign_keys = %d, %v; want 1", fk, err)
	}
}

func TestOpenCreatesTheFolderAndSerialisesWrites(t *testing.T) {
	dir := t.TempDir()
	conn, err := db.Open(url(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := os.Stat(filepath.Join(dir, "data", "planner.db")); err != nil {
		t.Error(err)
	}
	if n := conn.Stats().MaxOpenConnections; n != 1 {
		t.Errorf("MaxOpenConnections = %d, want 1", n)
	}
}

func TestOpenRefusesOtherUrls(t *testing.T) {
	for _, u := range []string{"postgresql://x/y", "data/planner.db", ""} {
		if conn, err := db.Open(u); err == nil {
			conn.Close()
			t.Errorf("Open(%q) succeeded", u)
		}
	}
}

func TestFreshDatabaseIsPythonsSchemaAt0003(t *testing.T) {
	want, err := os.ReadFile("testdata/schema-0002.sql")
	if err != nil {
		t.Fatal(err)
	}
	// Python's dump ends with the version row; Go's database is one step on
	wanted := strings.Replace(string(want), "alembic_version|0002\n", "alembic_version|0003\n", 1)
	if wanted == string(want) {
		t.Fatal("the fixture has no version row")
	}
	conn, _ := migrated(t)
	if got := normalised(t, conn); got != wanted {
		t.Errorf("schema differs from Python's\ngot:\n%s\nwant:\n%s", got, wanted)
	}
}

func TestSetupMovesPythonsDatabaseTo0003(t *testing.T) {
	conn, dir := at0002(t)
	before := normalised(t, conn)
	if err := db.Setup(conn, dir); err != nil {
		t.Fatal(err)
	}
	// A copy of the database as it was, made first
	names := backups(dir)
	if len(names) != 1 || !strings.HasPrefix(names[0], "planner-before-migration-") {
		t.Fatalf("backups = %v, want one planner-before-migration-*.db", names)
	}
	copied, err := sql.Open("sqlite3", "file:"+filepath.Join(dir, "backups", names[0])+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer copied.Close()
	if n := count(t, copied, "series"); n != 2 {
		t.Errorf("the copy has %d series, want the 2 there were", n)
	}
	if v := version(t, copied); v != "0002" {
		t.Errorf("the copy is at %s, want 0002", v)
	}
	// Series gone, the sync's memory cleared, the rest as it was
	if n := count(t, conn, "series"); n != 0 {
		t.Errorf("series = %d, want 0", n)
	}
	var hashes, ctags int
	conn.QueryRow("SELECT count(content_hash) FROM sources").Scan(&hashes)
	conn.QueryRow("SELECT count(ctag) FROM calendars").Scan(&ctags)
	if hashes != 0 || ctags != 0 {
		t.Errorf("content_hash set on %d sources, ctag on %d calendars; want none", hashes, ctags)
	}
	if got := version(t, conn); got != "0003" {
		t.Errorf("version = %s, want 0003", got)
	}
	if got, want := normalised(t, conn), strings.Replace(before, "alembic_version|0002", "alembic_version|0003", 1); got != want {
		t.Errorf("the schema changed\ngot:\n%s\nwant:\n%s", got, want)
	}
	var person struct {
		name, role, color, language, theme string
		active                             bool
	}
	err = conn.QueryRow("SELECT name, role, color, language, theme, is_active FROM people WHERE id = 1").
		Scan(&person.name, &person.role, &person.color, &person.language, &person.theme, &person.active)
	if err != nil || person.name != "Zoe" || person.role != "PARENT" || person.color != "#336699" ||
		person.language != "de" || person.theme != "light" || !person.active {
		t.Errorf("person = %+v, %v", person, err)
	}
	var credential, kind, lastError string
	var baseURL sql.NullString
	var lastSuccess sql.NullString
	err = conn.QueryRow("SELECT kind, credential, base_url, CAST(last_success_at AS TEXT), coalesce(last_error, '') FROM sources WHERE id = 2").
		Scan(&kind, &credential, &baseURL, &lastSuccess, &lastError)
	if err != nil || kind != "icloud_caldav" || credential != "v1:invented2" ||
		baseURL.String != "https://p01-caldav.example.org/123/" || lastError != "source_auth" {
		t.Errorf("source 2 = %q %q %v %q, %v", kind, credential, baseURL, lastError, err)
	}
	if err := conn.QueryRow("SELECT CAST(last_success_at AS TEXT) FROM sources WHERE id = 1").Scan(&lastSuccess); err != nil ||
		lastSuccess.String != "2026-12-01 08:00:00.000000" {
		t.Errorf("last_success_at = %v, %v", lastSuccess, err)
	}
	var name, color string
	var visible bool
	var person1 sql.NullInt64
	err = conn.QueryRow("SELECT name, color, visible, person_id FROM calendars WHERE id = 1").Scan(&name, &color, &visible, &person1)
	if err != nil || name != "Zoe" || color != "#ff0000" || !visible || person1.Int64 != 1 {
		t.Errorf("calendar 1 = %q %q %v %v, %v", name, color, visible, person1, err)
	}
	var wall string
	err = conn.QueryRow("SELECT family_color, wall_theme FROM settings WHERE id = 1").Scan(&color, &wall)
	if err != nil || color != "#123456" || wall != "pastel" {
		t.Errorf("settings = %q %q, %v", color, wall, err)
	}
	// Opened again, it is current: no second backup
	if err := db.Setup(conn, dir); err != nil {
		t.Fatal(err)
	}
	if got := backups(dir); len(got) != 1 {
		t.Errorf("backups after the second Setup: %v", got)
	}
}

func TestSetupRefusesOtherVersions(t *testing.T) {
	for _, version := range []string{"0001", "0004", ""} {
		t.Run(version, func(t *testing.T) {
			conn, dir := at0002(t)
			exec(t, conn, "UPDATE alembic_version SET version_num = ?", version)
			err := db.Setup(conn, dir)
			if err == nil || !strings.Contains(err.Error(), `"`+version+`"`) {
				t.Errorf("Setup error = %v, want one naming %q", err, version)
			}
			if names := backups(dir); len(names) != 0 {
				t.Errorf("a refused database was backed up: %v", names)
			}
			if n := count(t, conn, "series"); n != 2 {
				t.Errorf("series = %d, a refused database must stay as it is", n)
			}
		})
	}
}

func TestSetupRefusesAnUnversionedDatabase(t *testing.T) {
	conn, dir := opened(t)
	exec(t, conn, "CREATE TABLE something (id INTEGER)")
	if err := db.Setup(conn, dir); err == nil {
		t.Error("Setup accepted a database without alembic_version")
	}
	// Nor one that has the table but no version in it
	conn2, dir2 := at0002(t)
	exec(t, conn2, "DELETE FROM alembic_version")
	if err := db.Setup(conn2, dir2); err == nil {
		t.Error("Setup accepted an empty alembic_version")
	}
	if n := count(t, conn2, "series"); n != 2 {
		t.Errorf("series = %d, a refused database must stay as it is", n)
	}
}

func TestBackupBeforeMigration(t *testing.T) {
	conn, dir := at0002(t)
	if err := db.Setup(conn, dir); err != nil {
		t.Fatal(err)
	}
	var found int
	for _, name := range backups(dir) {
		if strings.Contains(name, "before-migration") {
			found++
		}
	}
	if found != 1 {
		t.Errorf("backups = %v, want one before-migration", backups(dir))
	}
}

func TestNoBackupForNewOrCurrentDatabase(t *testing.T) {
	conn, dir := opened(t)
	for range 2 {
		if err := db.Setup(conn, dir); err != nil {
			t.Fatal(err)
		}
	}
	if names := backups(dir); len(names) != 0 {
		t.Errorf("backups = %v, want none", names)
	}
}

// Nothing runs inside the migration that waits: it is one transaction, all or nothing
func TestAFailingStepLeavesTheDatabaseAt0002(t *testing.T) {
	conn, dir := at0002(t)
	exec(t, conn, "CREATE TRIGGER stays BEFORE DELETE ON series BEGIN SELECT RAISE(ABORT, 'boom'); END")
	if err := db.Setup(conn, dir); err == nil {
		t.Fatal("Setup went on")
	}
	if got := version(t, conn); got != "0002" {
		t.Errorf("version = %s, want 0002", got)
	}
	var hashes int
	conn.QueryRow("SELECT count(content_hash) FROM sources").Scan(&hashes)
	if n := count(t, conn, "series"); n != 2 || hashes != 1 {
		t.Errorf("series = %d, content_hash set on %d; want 2 and 1 (nothing changed)", n, hashes)
	}
}
