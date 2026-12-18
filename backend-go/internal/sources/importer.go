package sources

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/frankandreas/family-planner/backend-go/internal/crypto"
	"github.com/frankandreas/family-planner/backend-go/internal/db"
	"github.com/frankandreas/family-planner/backend-go/internal/db/q"
	"github.com/frankandreas/family-planner/backend-go/internal/ics"
	"github.com/frankandreas/family-planner/backend-go/internal/memtrim"
	"github.com/frankandreas/family-planner/backend-go/internal/store"
)

// dbConn is the one database connection. Downloads happen before a transaction on it, never inside.
type dbConn = *sql.DB

// ErrSourceGone: a parent deleted the source while it was being synced (or before). A sync skips it.
var ErrSourceGone = errors.New("sources: the source is gone")

// inTx is one write: it finishes even when the caller hangs up (or the scheduler is stopped), so a calendar is
// replaced completely or not at all.
func inTx(ctx context.Context, conn dbConn, fn func(tx *q.Queries) error) error {
	return store.InTx(context.WithoutCancel(ctx), conn, fn)
}

func sourceStillThere(ctx context.Context, tx *q.Queries, id int64) error {
	if _, err := tx.GetSource(ctx, id); errors.Is(err, sql.ErrNoRows) {
		return ErrSourceGone
	} else {
		return err
	}
}

func nullString(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }

// credential is the source's secret: the address, or the JSON of Apple ID and password. A token that doesn't open with
// the key is source_key; a missing key is a bug here (serve refuses to start without one).
func credential(src q.Source) (string, error) {
	plain, err := crypto.Decrypt(src.Credential)
	if errors.Is(err, crypto.ErrCannotDecrypt) {
		return "", fail(CodeKey)
	}
	return plain, err
}

// replaceSeries replaces all of a calendar's series, in the transaction given. hrefs: uid -> href and etag.
func replaceSeries(ctx context.Context, tx *q.Queries, calendarID int64, series []ics.Series, hrefs map[string]eventRef) error {
	if err := tx.DeleteSeriesOfCalendar(ctx, calendarID); err != nil {
		return err
	}
	for _, item := range series {
		row := q.InsertSeriesParams{
			CalendarID: calendarID, Uid: item.UID, Ics: item.ICS, FirstStart: db.UTCTime{Time: item.FirstStart.UTC()},
		}
		if item.LastEnd != nil {
			row.LastEnd = db.NullUTCTime{V: db.UTCTime{Time: item.LastEnd.UTC()}, Valid: true}
		}
		if ref, ok := hrefs[item.UID]; ok {
			row.Href, row.Etag = nullString(ref.Href), nullString(ref.ETag)
		}
		if err := tx.InsertSeries(ctx, row); err != nil {
			return err
		}
	}
	return nil
}

// eventRef is where a CalDAV event lives, and its etag.
type eventRef struct{ Href, ETag string }

// ReplaceSeries replaces all of a calendar's series at once; on any failure (a UID twice) nothing changes.
func ReplaceSeries(ctx context.Context, conn *sql.DB, calendarID int64, series []ics.Series) error {
	return inTx(ctx, conn, func(tx *q.Queries) error { return replaceSeries(ctx, tx, calendarID, series, nil) })
}

// One lock per source, a channel of one so that waiting ends with the context.
var (
	locks      = map[int64]chan struct{}{}
	locksGuard sync.Mutex
)

func lockOf(id int64) chan struct{} {
	locksGuard.Lock()
	defer locksGuard.Unlock()
	if lock, ok := locks[id]; ok {
		return lock
	}
	locks[id] = make(chan struct{}, 1)
	return locks[id]
}

// SyncSource imports one source now; its error code (or none) is stored on it. One sync per source at a time: a
// manual "Jetzt aktualisieren" during the scheduler's sync waits for it and takes its result instead of downloading
// again. A source that is gone is ErrSourceGone. The error is not the source's: that is stored on it (and a source
// that fails is no error here); only a canceled ctx, a database that fails or a source that is gone is.
func SyncSource(ctx context.Context, conn *sql.DB, sourceID int64, force bool) error {
	lock := lockOf(sourceID)
	var waitedSince time.Time
	waited := false
	select {
	case lock <- struct{}{}:
	default:
		waited, waitedSince = true, Now().UTC().Truncate(time.Microsecond) // the database keeps microseconds
		select {
		case lock <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	defer func() { <-lock }()
	// A big feed leaves the heap larger than the process needs: give it back a moment after the round
	defer memtrim.Soon()
	src, err := q.New(conn).GetSource(ctx, sourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSourceGone
	}
	if err != nil {
		return err
	}
	if waited {
		var finished time.Time
		for _, t := range []db.NullUTCTime{src.LastSuccessAt, src.LastErrorAt} {
			if t.Valid && t.V.Time.After(finished) {
				finished = t.V.Time
			}
		}
		if !finished.IsZero() && !finished.Before(waitedSince) {
			return nil
		}
	}
	code, err := run(ctx, conn, src, force)
	if err != nil {
		return err
	}
	return record(ctx, conn, src.ID, code)
}

// run syncs the source and says how it went: "" for well, else an error code. An unexpected error or panic is
// source_invalid and is logged with its type only.
func run(ctx context.Context, conn *sql.DB, src q.Source, force bool) (code string, ctxErr error) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("Source: unexpected panic", "source", src.ID, "type", fmt.Sprintf("%T", r))
			code, ctxErr = CodeInvalid, nil
		}
	}()
	var err error
	if src.Kind == "google_ical" {
		err = syncGoogle(ctx, conn, src, force)
	} else {
		err = syncCalDAV(ctx, conn, src, force)
	}
	var failure *Error
	switch {
	case err == nil:
		return "", nil
	case errors.As(err, &failure):
		return failure.Code, nil
	case errors.Is(err, ErrSourceGone):
		return "", err
	case ctx.Err() != nil:
		return "", ctx.Err()
	}
	// a bug or a feed we can't read: say which kind, never the message
	slog.Error("Source: unexpected error", "source", src.ID, "type", fmt.Sprintf("%T", err))
	return CodeInvalid, nil
}

// record stores how the sync went on the source.
func record(ctx context.Context, conn *sql.DB, id int64, code string) error {
	now := db.NullUTCTime{V: db.UTCTime{Time: Now().UTC()}, Valid: true}
	if code != "" {
		slog.Warn("Source failed", "source", id, "code", code)
	}
	err := inTx(ctx, conn, func(tx *q.Queries) error {
		if code == "" {
			return tx.SetSourceSuccess(ctx, q.SetSourceSuccessParams{LastSuccessAt: now, ID: id})
		}
		return tx.SetSourceError(ctx, q.SetSourceErrorParams{LastError: nullString(code), LastErrorAt: now, ID: id})
	})
	return err
}

// SyncAll imports every source in turn. A source deleted during the round is skipped, one that fails (or panics) doesn't
// hold up the others. Only a canceled ctx or a database that fails stops it.
func SyncAll(ctx context.Context, conn *sql.DB) error {
	ids, err := q.New(conn).SourceIDs(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := syncOne(ctx, conn, id); err != nil && !errors.Is(err, ErrSourceGone) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			slog.Error("Source: sync failed", "source", id, "type", fmt.Sprintf("%T", err))
		}
	}
	return nil
}

func syncOne(ctx context.Context, conn *sql.DB, id int64) (err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("Source: sync failed", "source", id, "type", fmt.Sprintf("%T", r))
			err = nil
		}
	}()
	return SyncSource(ctx, conn, id, false)
}
