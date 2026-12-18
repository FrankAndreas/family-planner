package sources

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/frankandreas/family-planner/backend-go/internal/crypto"
	"github.com/frankandreas/family-planner/backend-go/internal/db"
	"github.com/frankandreas/family-planner/backend-go/internal/db/q"
	"github.com/frankandreas/family-planner/backend-go/internal/sources/fakeweb"
)

// The tests' clock: the feeds' events are in autumn 2026, so are the window and its days.
var fixedNow = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

// env is one test's world (tests/conftest.py): an empty database, a data folder and key of its own, and the fake web.
type env struct {
	t    *testing.T
	conn *sql.DB
	web  *fakeweb.Web
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	t.Setenv("TZ", "")
	t.Setenv("SYNC_DISABLED", "1")
	keyFile := filepath.Join(dir, "enc_key")
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("planner-test-key"), 2))
	if err := os.WriteFile(keyFile, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENC_KEY_FILE", keyFile)
	conn, err := db.Open("sqlite:///" + filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Setup(conn, dir); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, conn: conn, web: fakeweb.New()}
	Transport, Now = e.web, func() time.Time { return fixedNow }
	t.Cleanup(func() {
		Transport, Now = nil, time.Now
		conn.Close()
	})
	return e
}

// addSource saves a source with its credential encrypted, as the API does.
func (e *env) addSource(kind, name, secret string) int64 {
	e.t.Helper()
	token, err := crypto.Encrypt(secret)
	if err != nil {
		e.t.Fatal(err)
	}
	res, err := e.conn.Exec("INSERT INTO sources (kind, name, credential) VALUES (?, ?, ?)", kind, name, token)
	if err != nil {
		e.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (e *env) sync(id int64, force ...bool) {
	e.t.Helper()
	if err := SyncSource(context.Background(), e.conn, id, len(force) > 0 && force[0]); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) source(id int64) q.Source {
	e.t.Helper()
	row, err := q.New(e.conn).GetSource(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return row
}

func (e *env) calendars(id int64) []q.Calendar {
	e.t.Helper()
	rows, err := q.New(e.conn).CalendarsOfSource(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return rows
}

// seriesRow is a stored series.
type seriesRow struct {
	CalendarID           int64
	UID, ICS, Href, ETag string
}

func (e *env) series(calendarID int64) []seriesRow {
	e.t.Helper()
	rows, err := e.conn.Query("SELECT calendar_id, uid, ics, COALESCE(href, ''), COALESCE(etag, '') FROM series WHERE calendar_id = ? ORDER BY uid", calendarID)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var found []seriesRow
	for rows.Next() {
		var r seriesRow
		if err := rows.Scan(&r.CalendarID, &r.UID, &r.ICS, &r.Href, &r.ETag); err != nil {
			e.t.Fatal(err)
		}
		found = append(found, r)
	}
	return found
}

// seriesUIDs are the UIDs of all the source's series, sorted.
func (e *env) seriesUIDs(sourceID int64) []string {
	e.t.Helper()
	uids := []string{}
	for _, c := range e.calendars(sourceID) {
		for _, s := range e.series(c.ID) {
			uids = append(uids, s.UID)
		}
	}
	sort.Strings(uids)
	return uids
}

func (e *env) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.conn.Exec(query, args...); err != nil {
		e.t.Fatal(err)
	}
}

// logs is a log buffer that goroutines may write to.
type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// captureLog sends everything slog says, at any level, to the returned buffer for the rest of the test.
func captureLog(t *testing.T) *logs {
	t.Helper()
	captured := &logs{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(captured, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return captured
}

func icloudSecret(password string) string {
	raw, _ := json.Marshal(map[string]string{"apple_id": "familie@example.com", "password": password})
	return string(raw)
}

func basicAuth(header string) (user, pass string, ok bool) {
	req := &http.Request{Header: http.Header{"Authorization": {header}}}
	return req.BasicAuth()
}
