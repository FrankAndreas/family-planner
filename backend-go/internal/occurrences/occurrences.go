// Package occurrences is what the screens show for a range (app/occurrences.py): every visible calendar's series
// expanded, one entry per event even when it is in several calendars (an invite: same UID, same start), listing all of
// them so the screen shows each one's colour.
package occurrences

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"time"

	"github.com/frankandreas/family-planner/backend-go/internal/config"
	"github.com/frankandreas/family-planner/backend-go/internal/db"
	"github.com/frankandreas/family-planner/backend-go/internal/db/q"
	"github.com/frankandreas/family-planner/backend-go/internal/ics"
)

// Entry is one event of the range. Start and End are as Python's isoformat: a timed event carries its offset
// ("2026-11-05T09:00:00+01:00"), an all-day one is a date ("2026-11-05"), its end the day after its last.
type Entry struct {
	Key         string  `json:"key"`
	UID         string  `json:"uid"`
	Title       string  `json:"title"`
	Start       string  `json:"start"`
	End         string  `json:"end"`
	AllDay      bool    `json:"all_day"`
	Location    string  `json:"location"`
	Description string  `json:"description"`
	CalendarIDs []int64 `json:"calendar_ids"`
}

type placed struct {
	Entry
	moment time.Time
}

// Between is the entries of the days from (included) to to (excluded), in the planner's zone; only the date of each
// counts. All-day entries come first on their day, then by start, then by title. A series that can't be expanded is
// left out (and logged by its calendar and the kind of error, never its text). Reading the database and expanding
// don't overlap: nothing here holds the connection while it expands.
func Between(ctx context.Context, conn *sql.DB, from, to time.Time) ([]Entry, error) {
	zone := config.TZ()
	begin := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, zone)
	finish := time.Date(to.Year(), to.Month(), to.Day(), 0, 0, 0, 0, zone)
	rows, err := q.New(conn).SeriesInRange(ctx, q.SeriesInRangeParams{
		Finish: db.UTCTime{Time: finish.UTC()},
		Begin:  db.NullUTCTime{V: db.UTCTime{Time: begin.UTC()}, Valid: true},
	})
	if err != nil {
		return nil, err
	}
	merged := map[string]*placed{}
	var order []*placed
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		expanded, err := ics.Expand(row.Ics, begin, finish, zone)
		if err != nil {
			// one series that can't be expanded must not leave the wall empty
			slog.Warn("Calendar: skipped a series that can't be expanded", "calendar", row.CalendarID,
				"type", fmt.Sprintf("%T", err))
			continue
		}
		for _, o := range expanded {
			key := o.UID + "|" + o.StartText()
			entry := merged[key]
			if entry == nil {
				entry = &placed{Entry: Entry{
					Key: key, UID: o.UID, Title: o.Title, Start: o.StartText(), End: o.EndText(), AllDay: o.AllDay,
					Location: o.Location, Description: o.Description, CalendarIDs: []int64{row.CalendarID},
				}, moment: o.Start}
				merged[key] = entry
				order = append(order, entry)
			} else if !slices.Contains(entry.CalendarIDs, row.CalendarID) {
				entry.CalendarIDs = append(entry.CalendarIDs, row.CalendarID)
				slices.Sort(entry.CalendarIDs)
			}
		}
	}
	// Python's sorted() is stable: entries that tie stay in the order they were found
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if !a.moment.Equal(b.moment) {
			return a.moment.Before(b.moment)
		}
		if a.AllDay != b.AllDay {
			return a.AllDay
		}
		return a.Title < b.Title
	})
	out := make([]Entry, len(order))
	for i, e := range order {
		out[i] = e.Entry
	}
	return out, nil
}
