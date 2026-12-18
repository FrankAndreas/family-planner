package apitest

// Invented iCalendar texts and the rows the tests start from (tests/calendars.py and tests/helpers.py; the repository is
// public: no real calendars).

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/frankandreas/family-planner/backend-go/internal/config"
	"github.com/frankandreas/family-planner/backend-go/internal/crypto"
	"github.com/frankandreas/family-planner/backend-go/internal/ics"
	"github.com/frankandreas/family-planner/backend-go/internal/sources"
)

const zurichTZ = `BEGIN:VTIMEZONE
TZID:Europe/Zurich
BEGIN:DAYLIGHT
TZOFFSETFROM:+0100
TZOFFSETTO:+0200
TZNAME:CEST
DTSTART:19700329T020000
RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU
END:DAYLIGHT
BEGIN:STANDARD
TZOFFSETFROM:+0200
TZOFFSETTO:+0100
TZNAME:CET
DTSTART:19701025T030000
RRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU
END:STANDARD
END:VTIMEZONE`

// VCal is a calendar of these events.
func VCal(events ...string) string {
	lines := append([]string{"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//test//planner//DE", zurichTZ}, events...)
	lines = append(lines, "END:VCALENDAR")
	return strings.ReplaceAll(strings.Join(lines, "\n"), "\n", "\r\n") + "\r\n"
}

// VEvent is an event titled "Termin".
func VEvent(uid string, lines ...string) string { return VEventTitled(uid, "Termin", lines...) }

// VEventTitled is an event with a title.
func VEventTitled(uid, summary string, lines ...string) string {
	all := append([]string{"BEGIN:VEVENT", "UID:" + uid, "DTSTAMP:20261101T000000Z", "SUMMARY:" + summary}, lines...)
	return strings.Join(append(all, "END:VEVENT"), "\n")
}

// Fussball is a weekly event with one day left out and one moved.
var Fussball = VCal(
	VEventTitled("fussball@test", "Fussball", "DTSTART;TZID=Europe/Zurich:20261001T160000",
		"DTEND;TZID=Europe/Zurich:20261001T173000", "RRULE:FREQ=WEEKLY;BYDAY=TH",
		"EXDATE;TZID=Europe/Zurich:20261112T160000"),
	VEventTitled("fussball@test", "Fussball (später)", "RECURRENCE-ID;TZID=Europe/Zurich:20261119T160000",
		"DTSTART;TZID=Europe/Zurich:20261119T173000", "DTEND;TZID=Europe/Zurich:20261119T190000"),
)

// Calendar is what AddCalendar makes of a calendar: a source "Mama" unless named otherwise, visible and enabled.
type Calendar struct {
	Name string
	// Person is the planner's id of whose calendar it is (0: the family's).
	Person  int64
	Color   string
	Hidden  bool
	Enabled *bool
}

// AddCalendar is a source with one calendar holding the events of text, as an import would leave it (helpers.add_calendar).
func (w *World) AddCalendar(text string, c Calendar) int64 {
	w.t.Helper()
	if c.Name == "" {
		c.Name = "Mama"
	}
	token, err := crypto.Encrypt("https://example.com/x.ics")
	if err != nil {
		w.t.Fatal(err)
	}
	res, err := w.DB.Exec(`INSERT INTO sources (kind, name, credential, last_success_at) VALUES ('google_ical', ?, ?, ?)`,
		c.Name, token, Now.UTC().Format("2006-01-02 15:04:05.000000"))
	if err != nil {
		w.t.Fatal(err)
	}
	source, _ := res.LastInsertId()
	enabled := c.Enabled == nil || *c.Enabled
	res, err = w.DB.Exec(`INSERT INTO calendars (source_id, remote_id, name, person_id, color, visible, enabled)
		VALUES (?, 'ics', ?, ?, ?, ?, ?)`, source, c.Name, nullInt(c.Person), nullText(c.Color), !c.Hidden, enabled)
	if err != nil {
		w.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	start, end := config.Window(Now)
	series, err := ics.Parse(text, [2]time.Time{start, end}, config.TZ())
	if err != nil {
		w.t.Fatal(err)
	}
	if err := sources.ReplaceSeries(context.Background(), w.DB, id, series); err != nil {
		w.t.Fatal(err)
	}
	return id
}

// Disabled is Calendar.Enabled for a calendar a parent hasn't ticked.
func Disabled() *bool { off := false; return &off }

func nullInt(n int64) sql.NullInt64 { return sql.NullInt64{Int64: n, Valid: n != 0} }

func nullText(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }

// Person is what AddPerson makes of a person: a child, active, without a colour unless set.
type Person struct {
	Color string
	Role  string
	// Gone: the hub no longer lists them (is_active false)
	Gone bool
}

// AddPerson is a person in the planner's table without the hub (helpers.add_person); it returns the planner's id.
func (w *World) AddPerson(name string, p Person) int64 {
	w.t.Helper()
	if p.Role == "" {
		p.Role = "CHILD"
	}
	var count int
	if err := w.DB.QueryRow("SELECT COUNT(*) FROM people").Scan(&count); err != nil {
		w.t.Fatal(err)
	}
	res, err := w.DB.Exec(`INSERT INTO people (hub_id, name, role, color, is_active) VALUES (?, ?, ?, ?, ?)`,
		1000+count, name, p.Role, nullText(p.Color), !p.Gone)
	if err != nil {
		w.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

// Count is the number of rows of a table (a fixed name of the test's, never a request's).
func (w *World) Count(table string) int {
	w.t.Helper()
	var n int
	if err := w.DB.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}
