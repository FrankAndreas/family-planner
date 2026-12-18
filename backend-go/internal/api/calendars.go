package api

// A calendar of a source, changed by a parent (settings_api.patch_calendar).

import (
	"context"
	"database/sql"
	"net/http"
	"regexp"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/frankandreas/family-planner/backend-go/internal/db/q"
	"github.com/frankandreas/family-planner/backend-go/internal/people"
	"github.com/frankandreas/family-planner/backend-go/internal/pytext"
	"github.com/frankandreas/family-planner/backend-go/internal/sources"
	"github.com/frankandreas/family-planner/backend-go/internal/store"
)

var colorPattern = regexp.MustCompile(`^#[0-9a-f]{6}$`)

// colour is a colour as stored: trimmed, in lower case, "#rrggbb" or 422 bad_color.
func colour(value string) (string, error) {
	value = strings.ToLower(pytext.Strip(value))
	if !colorPattern.MatchString(value) {
		return "", unprocessable("bad_color")
	}
	return value, nil
}

func (s *server) registerCalendarPatch() {
	loggedIn(s, huma.Operation{
		OperationID: "patch_calendar", Method: http.MethodPatch, Path: "/api/calendars/{calendar_id}",
		Tags: []string{"settings"}, Summary: "Patch Calendar",
	}, true, func(ctx context.Context, in *struct {
		ID   int64 `path:"calendar_id"`
		Body CalendarPatch
	}) (*struct{ Body SourceCalendarOut }, error) {
		out, err := s.patchCalendar(context.WithoutCancel(ctx), in.ID, in.Body)
		if err != nil {
			return nil, err
		}
		return &struct{ Body SourceCalendarOut }{out}, nil
	})
}

func (s *server) patchCalendar(ctx context.Context, id int64, in CalendarPatch) (SourceCalendarOut, error) {
	var was, now q.Calendar
	// Read, check and write in one transaction: no other change slips in between. Nothing slow happens inside
	err := store.InTx(ctx, s.DB, func(tx *q.Queries) error {
		var err error
		if was, err = tx.GetCalendar(ctx, id); err != nil {
			return noRows(err)
		}
		now = was
		if in.PersonID.Set {
			now.PersonID = sql.NullInt64{}
			if !in.PersonID.Null {
				person, err := tx.GetPerson(ctx, in.PersonID.Value)
				if err != nil && err != sql.ErrNoRows {
					return err
				}
				if err == sql.ErrNoRows || !people.FromRow(person).IsActive {
					return unprocessable("unknown_person")
				}
				now.PersonID = sql.NullInt64{Int64: person.ID, Valid: true}
			}
		}
		if in.Color.Set {
			now.Color = sql.NullString{}
			if !in.Color.Null && in.Color.Value != "" {
				value, err := colour(in.Color.Value)
				if err != nil {
					return err
				}
				now.Color = sql.NullString{String: value, Valid: true}
			}
		}
		if in.Visible != nil {
			now.Visible = *in.Visible
		}
		if in.Enabled != nil {
			now.Enabled = *in.Enabled
		}
		return tx.UpdateCalendar(ctx, q.UpdateCalendarParams{
			PersonID: now.PersonID, Color: now.Color, Visible: now.Visible, Enabled: now.Enabled, ID: id,
		})
	})
	if err != nil {
		return SourceCalendarOut{}, err
	}
	// Ticked now: its events come in (outside the transaction, a download)
	if now.Enabled && !was.Enabled {
		if err := sources.SyncSource(ctx, s.DB, was.SourceID, true); err != nil {
			return SourceCalendarOut{}, tried(err)
		}
	}
	row, err := q.New(s.DB).GetCalendar(ctx, id)
	if err != nil {
		return SourceCalendarOut{}, noRows(err)
	}
	return calendarOut(row), nil
}
