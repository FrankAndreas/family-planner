package sources

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frankandreas/family-planner/backend-go/internal/db/q"
	"github.com/frankandreas/family-planner/backend-go/internal/store"
)

// A manual "Jetzt aktualisieren" while the scheduler syncs the same source: one download, no false error, no duplicates.
func TestASyncThatWaitedForAnotherUsesItsResult(t *testing.T) {
	e := newEnv(t)
	e.web.Set(googleURL, one)
	id := e.addGoogle(googleURL, "Mama")
	firstInside, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.web.Before = func(*http.Request) {
		once.Do(func() { close(firstInside); <-release })
	}
	run := func() <-chan error {
		done := make(chan error, 1)
		go func() { done <- SyncSource(context.Background(), e.conn, id, true) }()
		return done
	}
	scheduler := run()
	<-firstInside
	manual := run()
	time.Sleep(300 * time.Millisecond) // the manual sync is waiting for the lock
	close(release)
	for _, done := range []<-chan error{scheduler, manual} {
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a sync didn't end")
		}
	}
	// The manual sync waited, found the scheduler's fresh result and didn't download again
	if got := len(e.web.Requests()); got != 1 {
		t.Errorf("%d downloads, want 1", got)
	}
	if e.source(id).LastError.Valid || len(e.calendars(id)) != 1 || !slices.Equal(e.seriesUIDs(id), []string{"one@test"}) {
		t.Errorf("source %+v, series %v", e.source(id), e.seriesUIDs(id))
	}
}

// The sync that was waited for was canceled and left nothing: the one that waited does its own sync.
func TestASyncThatWaitedForACanceledOneSyncsItself(t *testing.T) {
	e := newEnv(t)
	e.web.Set(googleURL, one)
	id := e.addGoogle(googleURL, "Mama")
	clock := fixedNow
	var guard sync.Mutex
	Now = func() time.Time { guard.Lock(); defer guard.Unlock(); return clock }
	advance := func() { guard.Lock(); clock = clock.Add(time.Minute); guard.Unlock() }
	e.sync(id) // an earlier result, before anyone waits
	firstInside := make(chan struct{})
	var once sync.Once
	e.web.Before = func(req *http.Request) {
		once.Do(func() { close(firstInside); <-req.Context().Done() })
	}
	ctx, cancel := context.WithCancel(context.Background())
	canceled := make(chan error, 1)
	go func() { canceled <- SyncSource(ctx, e.conn, id, true) }()
	<-firstInside
	advance()
	waiting := make(chan error, 1)
	go func() { waiting <- SyncSource(context.Background(), e.conn, id, true) }()
	time.Sleep(300 * time.Millisecond)
	cancel()
	if err := <-canceled; !errors.Is(err, context.Canceled) {
		t.Errorf("canceled sync: %v", err)
	}
	if err := <-waiting; err != nil {
		t.Error(err)
	}
	if got := len(e.web.Requests()); got != 3 {
		t.Errorf("%d downloads, want 3 (first, the canceled one, the waiting one's own)", got)
	}
	if src := e.source(id); src.LastError.Valid {
		t.Errorf("a canceled sync left an error: %+v", src)
	}
}

func TestASourceDeletedDuringTheRoundDoesntStopTheOthers(t *testing.T) {
	e := newEnv(t)
	var ids []int64
	for _, n := range []string{"a", "b", "c"} {
		url := "https://example.com/" + n + ".ics"
		e.web.Set(url, one)
		ids = append(ids, e.addGoogle(url, n))
	}
	e.web.Before = func(req *http.Request) {
		if strings.HasSuffix(req.URL.Path, "/a.ics") { // while the first source syncs, a parent deletes the second one
			e.exec("DELETE FROM sources WHERE id = ?", ids[1])
		}
	}
	if err := SyncAll(context.Background(), e.conn); err != nil {
		t.Fatal(err)
	}
	if !e.source(ids[2]).LastSuccessAt.Valid {
		t.Error("the third source wasn't synced")
	}
	if err := SyncSource(context.Background(), e.conn, ids[1], false); !errors.Is(err, ErrSourceGone) {
		t.Errorf("a deleted source: %v", err)
	}
}

// A source deleted while its download runs: nothing is written for it, and the sync says so.
func TestASourceDeletedWhileDownloadingIsGone(t *testing.T) {
	e := newEnv(t)
	e.web.Set(googleURL, one)
	id := e.addGoogle(googleURL, "Mama")
	e.web.Before = func(*http.Request) { e.exec("DELETE FROM sources WHERE id = ?", id) }
	if err := SyncSource(context.Background(), e.conn, id, false); !errors.Is(err, ErrSourceGone) {
		t.Errorf("err = %v", err)
	}
	var calendars int
	if err := e.conn.QueryRow("SELECT COUNT(*) FROM calendars").Scan(&calendars); err != nil || calendars != 0 {
		t.Errorf("calendars: %d %v", calendars, err)
	}
}

// A bug in one source's sync (here a panic where the request is made) is source_invalid for that source and the round
// goes on; the log names the type, not the message.
func TestAPanicInOneSourceIsSourceInvalidAndTheRoundGoesOn(t *testing.T) {
	e := newEnv(t)
	logged := captureLog(t)
	e.web.Set(googleURL, one)
	e.web.Set(otherURL, one)
	broken, good := e.addGoogle(googleURL, "Mama"), e.addGoogle(otherURL, "Papa")
	e.web.Before = func(req *http.Request) {
		if strings.Contains(req.URL.Path, "a%40example.com") || strings.Contains(req.URL.EscapedPath(), "a%40example.com") {
			panic("boom " + req.URL.String())
		}
	}
	if err := SyncAll(context.Background(), e.conn); err != nil {
		t.Fatal(err)
	}
	if got := e.source(broken).LastError.String; got != "source_invalid" {
		t.Errorf("broken: %q", got)
	}
	if !e.source(good).LastSuccessAt.Valid || !slices.Equal(e.seriesUIDs(good), []string{"one@test"}) {
		t.Errorf("good: %+v", e.source(good))
	}
	if strings.Contains(logged.String(), "boom") || strings.Contains(logged.String(), "s3cr3t") || !strings.Contains(logged.String(), "string") {
		t.Errorf("log: %s", logged)
	}
}

// While a source is slow the database stays free: a read answers at once (Task 5 asks /api/events here).
func TestEventsAnswerDuringASlowSync(t *testing.T) {
	e := newEnv(t)
	e.web.Set(googleURL, one)
	id := e.addGoogle(googleURL, "Mama")
	asked, release := make(chan struct{}), make(chan struct{})
	e.web.Before = func(*http.Request) { close(asked); <-release }
	done := make(chan error, 1)
	go func() { done <- SyncSource(context.Background(), e.conn, id, false) }()
	<-asked
	began := time.Now()
	row, err := store.Settings(context.Background(), q.New(e.conn))
	if err != nil || row.FamilyColor == "" {
		t.Errorf("settings: %+v %v", row, err)
	}
	var series int
	if err := e.conn.QueryRow("SELECT COUNT(*) FROM series").Scan(&series); err != nil {
		t.Error(err)
	}
	if took := time.Since(began); took > 200*time.Millisecond {
		t.Errorf("the reads took %v during a slow source", took)
	}
	time.Sleep(2 * time.Second) // the source stays slow for 2 s in all
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := e.seriesUIDs(id); !slices.Equal(got, []string{"one@test"}) {
		t.Errorf("series = %v", got)
	}
}

// A hung-up caller (or a stopped scheduler) ends the download, and leaves the source as it was.
func TestACanceledSyncRecordsNothing(t *testing.T) {
	e := newEnv(t)
	e.web.Set(googleURL, one)
	id := e.addGoogle(googleURL, "Mama")
	ctx, cancel := context.WithCancel(context.Background())
	e.web.Before = func(*http.Request) { cancel() }
	if err := SyncSource(ctx, e.conn, id, false); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	if src := e.source(id); src.LastError.Valid || src.LastSuccessAt.Valid {
		t.Errorf("source = %+v", src)
	}
}
