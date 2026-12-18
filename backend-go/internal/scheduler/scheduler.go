// Package scheduler is the background work, in the app's own process (app/scheduler.py): every source every 300 s,
// and the nightly backup once the clock in the planner's zone passes 03:00.
package scheduler

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/frankandreas/family-planner/backend-go/internal/config"
	"github.com/frankandreas/family-planner/backend-go/internal/nightly"
	"github.com/frankandreas/family-planner/backend-go/internal/sources"
)

const (
	// Interval is the time between two rounds of syncing.
	Interval = 300 * time.Second
	// StopTimeout is how long Stop waits for a running sync (a download may take up to 20 s per request); the compose
	// file's stop_grace_period is longer.
	StopTimeout = 30 * time.Second
	// BackupHour: the nightly backup is made from this hour of the planner's day.
	BackupHour = 3
)

// Options are what a test changes; the zero value is the real scheduler.
type Options struct {
	Interval, StopTimeout time.Duration
	// Now is the clock (the planner's zone is applied to it).
	Now func() time.Time
	// Sync is a round of syncing, Backup the night's backup, LastDay the day of the newest one.
	Sync    func(ctx context.Context) error
	Backup  func() error
	LastDay func() (nightly.Day, bool)
	// Due decides whether the backup is due, as BackupDue.
	Due func(now time.Time, last nightly.Day, ok bool) bool
}

// BackupDue: from 03:00 on, and that day has no backup yet (so a restart doesn't make a second one).
func BackupDue(now time.Time, last nightly.Day, ok bool) bool {
	return now.Hour() >= BackupHour && (!ok || nightly.DayOf(now) != last)
}

type runner struct {
	stopping chan struct{} // closed by Stop
	done     chan struct{} // closed when the loop has ended
	cancel   context.CancelFunc
	timeout  time.Duration
}

var (
	mu      sync.Mutex
	current *runner
)

// Start begins the loop in the background, unless SYNC_DISABLED=1 or it runs already.
func Start(conn *sql.DB) { StartWith(conn, Options{}) }

// StartWith is Start with options.
func StartWith(conn *sql.DB, o Options) {
	if config.Env("SYNC_DISABLED", "") == "1" {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if current != nil {
		return
	}
	if o.Interval == 0 {
		o.Interval = Interval
	}
	if o.StopTimeout == 0 {
		o.StopTimeout = StopTimeout
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Sync == nil {
		o.Sync = func(ctx context.Context) error { return sources.SyncAll(ctx, conn) }
	}
	if o.Backup == nil {
		o.Backup = func() error { return nightly.Nightly(conn) }
	}
	if o.LastDay == nil {
		o.LastDay = nightly.LastDay
	}
	if o.Due == nil {
		o.Due = BackupDue
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &runner{stopping: make(chan struct{}), done: make(chan struct{}), cancel: cancel, timeout: o.StopTimeout}
	current = r
	go r.loop(ctx, o)
}

func (r *runner) isStopping() bool {
	select {
	case <-r.stopping:
		return true
	default:
		return false
	}
}

func (r *runner) loop(ctx context.Context, o Options) {
	defer close(r.done)
	defer func() {
		// never let a bug here take the app down; the type only, messages may carry addresses
		if p := recover(); p != nil {
			slog.Error("The sync loop has stopped", "type", fmt.Sprintf("%T", p))
		}
	}()
	last, haveLast := o.LastDay()
	for !r.isStopping() {
		r.round(ctx, o)
		now := o.Now().In(config.TZ())
		// A stop during the night's sync leaves the backup to the next start (nightly.LastDay)
		if !r.isStopping() && o.Due(now, last, haveLast) {
			if err := safely(o.Backup); err != nil {
				slog.Error("Backup failed", "type", fmt.Sprintf("%T", err))
			} else {
				last, haveLast = nightly.DayOf(now), true
			}
		}
		select {
		case <-r.stopping:
		case <-time.After(o.Interval):
		}
	}
}

func (r *runner) round(ctx context.Context, o Options) {
	defer func() {
		if p := recover(); p != nil {
			slog.Error("Sync failed", "type", fmt.Sprintf("%T", p))
		}
	}()
	if err := o.Sync(ctx); err != nil && ctx.Err() == nil {
		slog.Error("Sync failed", "type", fmt.Sprintf("%T", err))
	}
}

// safely is fn, with a panic as an error (its type only).
func safely(fn func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%T", p)
		}
	}()
	return fn()
}

// Stop lets a running sync finish (its import is one transaction either way), then ends the loop. After StopTimeout it
// gives up: the sync is told to cancel, and the caller goes on (the process exits anyway).
func Stop() {
	mu.Lock()
	r := current
	current = nil
	mu.Unlock()
	if r == nil {
		return
	}
	close(r.stopping)
	select {
	case <-r.done:
	case <-time.After(r.timeout):
		slog.Warn("A sync was still running at the stop and is cut off")
		r.cancel()
	}
}
