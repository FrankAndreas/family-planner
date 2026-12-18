package api

// What the screens read without a login (public_api.py): the events of a range, the calendars, the config.

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/frankandreas/family-planner/backend-go/internal/apierr"
	"github.com/frankandreas/family-planner/backend-go/internal/config"
	"github.com/frankandreas/family-planner/backend-go/internal/db"
	"github.com/frankandreas/family-planner/backend-go/internal/db/q"
	"github.com/frankandreas/family-planner/backend-go/internal/occurrences"
	"github.com/frankandreas/family-planner/backend-go/internal/store"
)

const (
	// maxDays is the longest range of events a screen may ask for.
	maxDays = 62
	// defaultPersonColor is what the hub shows for a person without a colour (copies: frontend/src/calendar/colors.ts,
	// family-hub frontend/src/person.ts).
	defaultPersonColor = "#64748b"
)

type eventsInput struct {
	From string `query:"from" format:"date" required:"true" doc:"First day (YYYY-MM-DD)"`
	To   string `query:"to" format:"date" required:"true" doc:"The day after the last day (YYYY-MM-DD)"`
}

func notFound() error { return apierr.New(http.StatusNotFound, "not_found", nil) }

func unprocessable(code string) error { return apierr.New(http.StatusUnprocessableEntity, code, nil) }

func (s *server) registerEvents() {
	huma.Register(s.api, huma.Operation{
		OperationID: "events", Method: http.MethodGet, Path: "/api/events", Tags: []string{"public"}, Summary: "Events",
	}, func(ctx context.Context, in *eventsInput) (*struct{ Body []EventOut }, error) {
		// The format is checked by the schema
		from, err1 := time.Parse(time.DateOnly, in.From)
		to, err2 := time.Parse(time.DateOnly, in.To)
		if err := errors.Join(err1, err2); err != nil {
			return nil, unprocessable("bad_range")
		}
		// Pydantic's date has no year 0
		for name, day := range map[string]time.Time{"from": from, "to": to} {
			if day.Year() < 1 {
				return nil, &apierr.Error{Status: http.StatusUnprocessableEntity, Detail: []apierr.ValidationItem{
					{Type: "date_parsing", Loc: []any{"query", name}, Msg: "Input should be a valid date in the format YYYY-MM-DD, year 0 is out of range"},
				}}
			}
		}
		if !to.After(from) {
			return nil, unprocessable("bad_range")
		}
		if to.Sub(from) > maxDays*24*time.Hour {
			return nil, unprocessable("range_too_long")
		}
		found, err := occurrences.Between(ctx, s.DB, from, to)
		if err != nil {
			return nil, err
		}
		out := make([]EventOut, len(found))
		for i, e := range found {
			out[i] = EventOut(e)
		}
		return &struct{ Body []EventOut }{out}, nil
	})

	huma.Register(s.api, huma.Operation{
		OperationID: "calendars", Method: http.MethodGet, Path: "/api/calendars", Tags: []string{"public"},
		Summary: "Calendars",
	}, func(ctx context.Context, _ *struct{}) (*struct{ Body []CalendarOut }, error) {
		found, err := s.calendars(ctx)
		if err != nil {
			return nil, err
		}
		return &struct{ Body []CalendarOut }{found}, nil
	})

	huma.Register(s.api, huma.Operation{
		OperationID: "config", Method: http.MethodGet, Path: "/api/config", Tags: []string{"public"},
		Summary: "Public Config",
	}, func(ctx context.Context, _ *struct{}) (*struct{ Body ConfigOut }, error) {
		out, err := s.publicConfig(ctx)
		if err != nil {
			return nil, err
		}
		return &struct{ Body ConfigOut }{out}, nil
	})
}

// calendarColor is the person's colour from the hub (a person has one colour in every app), else the calendar's own,
// else the family colour. The stored own colour of a person's calendar stays unused, so it comes back when the calendar
// goes back to "Familie".
func calendarColor(row q.ScreenCalendarsRow, familyColor string) string {
	if row.PersonIsActive.Valid && row.PersonIsActive.Bool {
		if row.PersonColor.Valid && row.PersonColor.String != "" {
			return row.PersonColor.String
		}
		return defaultPersonColor
	}
	if row.OwnColor.Valid && row.OwnColor.String != "" {
		return row.OwnColor.String
	}
	return familyColor
}

func (s *server) calendars(ctx context.Context) ([]CalendarOut, error) {
	settings, err := store.Settings(ctx, q.New(s.DB))
	if err != nil {
		return nil, err
	}
	rows, err := q.New(s.DB).ScreenCalendars(ctx)
	if err != nil {
		return nil, err
	}
	found := make([]CalendarOut, 0, len(rows))
	for _, row := range rows {
		out := CalendarOut{
			ID: row.ID, Name: row.Name, Color: calendarColor(row, settings.FamilyColor), Visible: row.Visible,
			OK: !row.LastError.Valid,
		}
		if row.PersonIsActive.Valid && row.PersonIsActive.Bool {
			out.Person = &PersonRef{ID: row.PersonID.Int64, Name: row.PersonName.String}
		}
		if row.LastSuccessAt.Valid {
			at := row.LastSuccessAt.V
			out.LastSuccessAt = &at
		}
		found = append(found, out)
	}
	return found, nil
}

func (s *server) publicConfig(ctx context.Context) (ConfigOut, error) {
	// max() comes back as SQLite's text, past the column's type
	synced, err := q.New(s.DB).LastSuccessOfAnySource(ctx)
	if err != nil {
		return ConfigOut{}, err
	}
	settings, err := store.Settings(ctx, q.New(s.DB))
	if err != nil {
		return ConfigOut{}, err
	}
	out := ConfigOut{
		Language: config.DefaultLanguage(), FamilyColor: settings.FamilyColor, WallTheme: store.WallTheme(settings),
	}
	if synced != nil {
		var at db.UTCTime
		if err := at.Scan(synced); err != nil {
			return ConfigOut{}, err
		}
		out.SyncedAt = &at
	}
	return out, nil
}
