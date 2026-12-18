package scheduler_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frankandreas/family-planner/backend-go/internal/config"
	"github.com/frankandreas/family-planner/backend-go/internal/db"
	"github.com/frankandreas/family-planner/backend-go/internal/nightly"
	"github.com/frankandreas/family-planner/backend-go/internal/scheduler"
)

// run starts the scheduler with this sync, as the Python tests do (SYNC_DISABLED unset, the backup never due), and
// stops it when the test ends.
func run(t *testing.T, sync func(context.Context) error, more ...func(*scheduler.Options)) {
	t.Helper()
	t.Setenv("SYNC_DISABLED", "")
	t.Setenv("TZ", "")
	o := scheduler.Options{
		Sync: sync,
		Due:  func(time.Time, nightly.Day, bool) bool { return false },
	}
	for _, f := range more {
		f(&o)
	}
	scheduler.StartWith(nil, o)
	t.Cleanup(scheduler.Stop)
}

func within(t *testing.T, what string, c <-chan struct{}) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: nothing after 5 seconds", what)
	}
}

func TestStopWaitsForARunningSync(t *testing.T) {
	entered, finished := make(chan struct{}), make(chan struct{})
	run(t, func(context.Context) error {
		close(entered)
		time.Sleep(300 * time.Millisecond)
		close(finished)
		return nil
	})
	within(t, "the sync", entered)
	scheduler.Stop()
	select {
	case <-finished:
	default:
		t.Error("Stop returned before the sync was done")
	}
}

func TestStopGivesUpAfterTheTimeout(t *testing.T) {
	entered := make(chan struct{})
	canceled := make(chan struct{})
	run(t, func(ctx context.Context) error {
		close(entered)
		select {
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
			close(canceled)
		}
		return nil
	}, func(o *scheduler.Options) { o.StopTimeout = 200 * time.Millisecond })
	within(t, "the sync", entered)
	began := time.Now()
	scheduler.Stop()
	if took := time.Since(began); took > time.Second {
		t.Errorf("Stop took %v", took)
	}
	within(t, "the cancel of the sync", canceled) // a download in it ends too
}

func TestAStopDuringTheNightSyncSkipsTheBackup(t *testing.T) {
	entered := make(chan struct{})
	var backups atomic.Int32
	run(t, func(context.Context) error {
		close(entered)
		time.Sleep(300 * time.Millisecond)
		return nil
	}, func(o *scheduler.Options) {
		o.Due = func(time.Time, nightly.Day, bool) bool { return true }
		o.Backup = func() error { backups.Add(1); return nil }
	})
	within(t, "the sync", entered)
	scheduler.Stop()
	if got := backups.Load(); got != 0 {
		t.Errorf("%d backups after a stop", got)
	}
}

func TestStopAfterTheLoopDiedDoesntRaise(t *testing.T) {
	run(t, func(context.Context) error { return nil }, func(o *scheduler.Options) {
		o.LastDay = func() (nightly.Day, bool) { panic("disk") }
	})
	time.Sleep(50 * time.Millisecond)
	scheduler.Stop()
}

func TestRestartAfter3DoesNotBackUpAgainTheSameDay(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	t.Setenv("TZ", "")
	conn, err := db.Open("sqlite:///" + filepath.Join(dir, "planner.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := db.Setup(conn, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := nightly.Make(conn, "nightly"); err != nil {
		t.Fatal(err)
	}
	today := time.Now().In(config.TZ())
	evening := time.Date(today.Year(), today.Month(), today.Day(), 22, 0, 0, 0, today.Location())
	last, ok := nightly.LastDay()
	if scheduler.BackupDue(evening, last, ok) {
		t.Error("due again on the day of the last backup")
	}
	if !scheduler.BackupDue(evening, nightly.Day{}, false) {
		t.Error("not due without a backup")
	}
}

func TestTheBackupIsDueFrom3AndOncePerDay(t *testing.T) {
	zone := time.FixedZone("planner", 3600)
	day := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, zone) }
	yesterday, today := nightly.DayOf(day(17, 5, 0)), nightly.DayOf(day(18, 5, 0))
	for _, c := range []struct {
		now  time.Time
		last nightly.Day
		ok   bool
		want bool
	}{
		{day(18, 2, 59), yesterday, true, false},
		{day(18, 3, 0), yesterday, true, true},
		{day(18, 3, 0), today, true, false},
		{day(18, 23, 59), today, true, false},
		{day(18, 4, 0), nightly.Day{}, false, true},
		{day(18, 1, 0), nightly.Day{}, false, false},
	} {
		if got := scheduler.BackupDue(c.now, c.last, c.ok); got != c.want {
			t.Errorf("%v last %v/%v: %v, want %v", c.now, c.last, c.ok, got, c.want)
		}
	}
}

// The loop: sync, then the backup when it is due (once, with the clock injected), then the next round after the interval.
func TestTheLoopSyncsEveryIntervalAndBacksUpOncePerDay(t *testing.T) {
	var rounds, backups atomic.Int32
	var mu sync.Mutex
	clock := time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC)
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	third := make(chan struct{})
	run(t, func(context.Context) error {
		if rounds.Add(1) == 4 {
			close(third)
		}
		mu.Lock()
		clock = clock.Add(time.Hour) // each round is an hour later: 03:00 at the first, 04:00 at the second...
		mu.Unlock()
		return nil
	}, func(o *scheduler.Options) {
		o.Interval = 10 * time.Millisecond
		o.Now = now
		o.LastDay = func() (nightly.Day, bool) { return nightly.Day{}, false }
		o.Due = scheduler.BackupDue
		o.Backup = func() error { backups.Add(1); return nil }
	})
	within(t, "the fourth round", third)
	scheduler.Stop()
	if got := backups.Load(); got != 1 {
		t.Errorf("%d backups in a day, want 1", got)
	}
}

// A failing round, a panicking one or a failing backup don't end the loop.
func TestFailuresDoNotEndTheLoop(t *testing.T) {
	var rounds atomic.Int32
	enough := make(chan struct{})
	run(t, func(context.Context) error {
		switch rounds.Add(1) {
		case 1:
			return errors.New("https://example.com/secret-address failed")
		case 2:
			panic("https://example.com/secret-address")
		case 4:
			close(enough)
		}
		return nil
	}, func(o *scheduler.Options) {
		o.Interval = 10 * time.Millisecond
		o.Due = func(time.Time, nightly.Day, bool) bool { return true }
		o.Backup = func() error { return errors.New("disk") }
	})
	within(t, "the fourth round", enough)
}

func TestSyncDisabledDoesNotStart(t *testing.T) {
	t.Setenv("SYNC_DISABLED", "1")
	var rounds atomic.Int32
	scheduler.StartWith((*sql.DB)(nil), scheduler.Options{Sync: func(context.Context) error { rounds.Add(1); return nil }})
	t.Cleanup(scheduler.Stop)
	time.Sleep(100 * time.Millisecond)
	if rounds.Load() != 0 {
		t.Error("the scheduler ran with SYNC_DISABLED=1")
	}
}

func TestStartTwiceRunsOneLoop(t *testing.T) {
	var running, most atomic.Int32
	entered := make(chan struct{}, 4)
	sync := func(context.Context) error {
		n := running.Add(1)
		if n > most.Load() {
			most.Store(n)
		}
		entered <- struct{}{}
		time.Sleep(100 * time.Millisecond)
		running.Add(-1)
		return nil
	}
	run(t, sync)
	run(t, sync)
	<-entered
	time.Sleep(50 * time.Millisecond)
	scheduler.Stop()
	if most.Load() != 1 {
		t.Errorf("%d syncs at once", most.Load())
	}
}
