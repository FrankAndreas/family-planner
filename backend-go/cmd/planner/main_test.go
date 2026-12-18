package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/frankandreas/family-planner/backend-go/internal/api"
	"github.com/frankandreas/family-planner/backend-go/internal/crypto"
	"github.com/frankandreas/family-planner/backend-go/internal/db"
)

func TestServeListensOn8000OrTheGivenPort(t *testing.T) {
	cases := []struct {
		args []string
		addr string
	}{
		{nil, ":8000"},
		{[]string{"--port", "8101"}, ":8101"},
		{[]string{"--port=8101"}, ":8101"},
	}
	for _, c := range cases {
		addr, err := serveAddr(c.args)
		if err != nil || addr != c.addr {
			t.Errorf("%v: %q %v, want %q", c.args, addr, err, c.addr)
		}
	}
	for _, bad := range [][]string{{"--port"}, {"--port", "x"}, {"--port", "0"}, {"--port", "70000"}, {"other"}} {
		if addr, err := serveAddr(bad); err == nil {
			t.Errorf("%v: %q, want an error", bad, addr)
		}
	}
}

// environment points the database, data folder and key at a folder of the test's own
func environment(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	t.Setenv("DATABASE_URL", "sqlite:///"+filepath.Join(dir, "planner.db"))
	t.Setenv("DATA_DIR", dir)
	t.Setenv("TZ", "")
	t.Setenv("SYNC_DISABLED", "1")
	key := filepath.Join(dir, "enc_key")
	if err := os.WriteFile(key, []byte("cGxhbm5lci10ZXN0LWtleXBsYW5uZXItdGVzdC1rZXk="), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENC_KEY_FILE", key)
	return dir
}

func within[T any](t *testing.T, what string, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: nothing after 10 seconds", what)
		panic("unreachable")
	}
}

// Python refuses to start without a usable key, with the hint of how to make one; it touches nothing before that
func TestServeRefusesToStartWithoutAUsableKey(t *testing.T) {
	dir := environment(t)
	for name, content := range map[string]*string{"missing": nil, "not base64": ptr("not base64!"), "short": ptr("dG9vIHNob3J0")} {
		key := filepath.Join(dir, "enc_key")
		os.Remove(key)
		if content != nil {
			os.WriteFile(key, []byte(*content), 0o600)
		}
		err := serve(context.Background(), []string{"--port=18999"})
		if err == nil || !strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), "head -c 32 /dev/urandom | base64 > "+key) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "planner.db")); err == nil {
			t.Errorf("%s: the database was made", name)
		}
	}
}

func ptr(s string) *string { return &s }

func TestServeRefusesAnUnknownTZ(t *testing.T) {
	environment(t)
	t.Setenv("TZ", "Mars/Olympus")
	if err := serve(context.Background(), []string{"--port=18999"}); err == nil || !strings.Contains(err.Error(), "Mars/Olympus") {
		t.Errorf("err = %v", err)
	}
}

// A taken port ends serve before it changes the database
func TestATakenPortEndsServeBeforeTheDatabaseIsTouched(t *testing.T) {
	dir := environment(t)
	taken, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	ended := make(chan error, 1)
	go func() {
		ended <- serve(context.Background(), []string{"--port", strconv.Itoa(taken.Addr().(*net.TCPAddr).Port)})
	}()
	if err := within(t, "serve", ended); !errors.Is(err, syscall.EADDRINUSE) {
		t.Errorf("serve: %v, want the port in use", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "backups")); err == nil {
		t.Error("the start ran")
	}
}

// Serve sets the database up, answers, and on the stop signal finishes what runs and closes
func TestServeAnswersAndStopsOnTheSignal(t *testing.T) {
	environment(t)
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	free.Close()
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- serve(ctx, []string{"--port", strconv.Itoa(port)}) }()
	var resp *http.Response
	for range 100 {
		if resp, err = http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/health"); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || strings.TrimSpace(string(body)) != `{"status":"ok"}` {
		t.Errorf("health: %d %s", resp.StatusCode, body)
	}
	if err := healthcheck([]string{"--port", strconv.Itoa(port)}); err != nil {
		t.Errorf("healthcheck: %v", err)
	}
	stop()
	if err := within(t, "serve", ended); err != nil {
		t.Errorf("serve ended with %v", err)
	}
	if err := healthcheck([]string{"--port", strconv.Itoa(port)}); err == nil {
		t.Error("healthcheck passed on a stopped server")
	}
}

// The scheduler runs from the start of serve (a source at a closed local port fails at once: no network), and the stop
// signal ends serve with it
func TestServeRunsTheSchedulerAndStopsItOnTheSignal(t *testing.T) {
	environment(t)
	t.Setenv("SYNC_DISABLED", "")
	dead, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := "http://" + dead.Addr().String() + "/calendar.ics"
	dead.Close()
	conn, err := db.Open(databaseURL())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Setup(conn, os.Getenv("DATA_DIR")); err != nil {
		t.Fatal(err)
	}
	token, err := crypto.Encrypt(address)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec("INSERT INTO sources (kind, name, credential) VALUES ('google_ical', 'Mama', ?)", token); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	free.Close()
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- serve(ctx, []string{"--port", strconv.Itoa(port)}) }()
	reader, err := db.Open(databaseURL())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var lastError string
	for range 100 {
		var found sql.NullString
		if err := reader.QueryRow("SELECT last_error FROM sources").Scan(&found); err == nil && found.Valid {
			lastError = found.String
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if lastError != "source_unreachable" {
		t.Errorf("last_error = %q: the scheduler didn't run", lastError)
	}
	stop()
	if err := within(t, "serve", ended); err != nil {
		t.Errorf("serve ended with %v", err)
	}
}

func TestBackupAndRestoreCommandsCopyTheDatabaseOfDATABASE_URL(t *testing.T) {
	environment(t)
	conn, err := db.Open(databaseURL())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Setup(conn, os.Getenv("DATA_DIR")); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	var out bytes.Buffer
	if err := backup([]string{"-"}, &out); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(out.Bytes(), []byte("SQLite format 3\x00")) {
		t.Fatalf("not an SQLite file: %q", out.Bytes()[:min(16, out.Len())])
	}
	if err := restore([]string{"-"}, bytes.NewReader(out.Bytes())); err != nil {
		t.Fatal(err)
	}
	if err := restore([]string{"-"}, strings.NewReader("no database")); err == nil {
		t.Error("restored something that is no database")
	}
	if backup(nil, io.Discard) == nil || backup([]string{"a", "b"}, io.Discard) == nil || restore([]string{"a", "b"}, nil) == nil {
		t.Error("a wrong number of arguments was taken")
	}
}

func TestOpenapiPrintsTheDocument(t *testing.T) {
	var out bytes.Buffer
	if err := openapi(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"title": "Family Planner API"`) {
		t.Errorf("document: %.80s", out.String())
	}
}

// The container has no tzdata of its own to rely on: time/tzdata is linked in, so the planner's zone loads even where
// ZONEINFO points nowhere.
func TestTimeZoneIsBuiltIn(t *testing.T) {
	t.Setenv("ZONEINFO", t.TempDir())
	if _, err := time.LoadLocation("Europe/Zurich"); err != nil {
		t.Fatal(err)
	}
}

func TestDatabaseURLDefault(t *testing.T) {
	os.Unsetenv("DATABASE_URL")
	t.Setenv("DATABASE_URL", "") // restores at the end
	os.Unsetenv("DATABASE_URL")
	if got := databaseURL(); got != "sqlite:///./data/planner.db" {
		t.Errorf("default = %q", got)
	}
	t.Setenv("DATABASE_URL", "sqlite:////x/y.db")
	if got := databaseURL(); got != "sqlite:////x/y.db" {
		t.Errorf("set = %q", got)
	}
}

func TestUnknownCommand(t *testing.T) {
	if err := run(context.Background(), []string{"bogus"}, nil, io.Discard); err == nil || !strings.Contains(err.Error(), "bogus") {
		t.Errorf("err = %v", err)
	}
}

// A request that outlives the stop (add-source after a slow Discover, a manual sync) runs on a context nobody cancels:
// the database is closed only after it has written, as uvicorn waits for running requests.
func TestServeClosesTheDatabaseOnlyAfterADetachedRequestHasWritten(t *testing.T) {
	environment(t)
	conn, err := db.Open(databaseURL())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Setup(conn, os.Getenv("DATA_DIR")); err != nil {
		t.Fatal(err)
	}
	started, release, wrote := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release // the sync is still talking to the calendar server
		_, err := conn.Exec("UPDATE settings SET wall_theme = 'light'")
		wrote <- err
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() {
		ended <- (&app{conn: conn, handler: api.Track(slow)}).serve(ctx, listener, 100*time.Millisecond)
	}()
	go func() {
		if resp, err := http.Get("http://" + listener.Addr().String() + "/"); err == nil {
			resp.Body.Close()
		}
	}()
	<-started
	stop()
	select {
	case err := <-ended:
		t.Fatalf("serve ended (%v) while a request still had to write", err)
	case <-time.After(500 * time.Millisecond): // the grace is over: the connection is cut, the request goes on
	}
	close(release)
	if err := <-wrote; err != nil {
		t.Errorf("the write of the request that outlived the stop failed: %v", err)
	}
	if err := within(t, "serve", ended); err != nil {
		t.Errorf("serve ended with %v", err)
	}
}
