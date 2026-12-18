package db_test

import (
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/frankandreas/family-planner/backend-go/internal/db"
)

func TestUTCTimeIsStoredAsNaiveUTCWithTheFraction(t *testing.T) {
	zurich, _ := time.LoadLocation("Europe/Zurich")
	for in, want := range map[time.Time]string{
		time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC):                   "2026-11-05 09:00:00.000000",
		time.Date(2026, 11, 5, 9, 0, 0, 123456000, time.UTC):           "2026-11-05 09:00:00.123456",
		time.Date(2026, 7, 1, 11, 30, 0, 5000, zurich):                 "2026-07-01 09:30:00.000005",
		time.Date(2026, 11, 5, 10, 0, 0, 0, time.FixedZone("x", 3600)): "2026-11-05 09:00:00.000000",
	} {
		got, err := db.UTCTime{Time: in}.Value()
		if err != nil || got != want {
			t.Errorf("Value(%v) = %v, %v; want %s", in, got, err, want)
		}
	}
}

func TestUTCTimeReadsWhatPythonStored(t *testing.T) {
	for _, in := range []any{"2026-11-05 09:00:00.123456", []byte("2026-11-05 09:00:00.123456"), "2026-11-05 09:00:00", time.Date(2026, 11, 5, 9, 0, 0, 123456000, time.UTC)} {
		var got db.UTCTime
		if err := got.Scan(in); err != nil {
			t.Errorf("Scan(%v): %v", in, err)
			continue
		}
		if got.Location() != time.UTC || got.Year() != 2026 || got.Hour() != 9 {
			t.Errorf("Scan(%v) = %v", in, got)
		}
	}
	var bad db.UTCTime
	if bad.Scan("yesterday") == nil || bad.Scan(42) == nil {
		t.Error("garbage was read as a time")
	}
}

// As Python's isoformat() of an aware UTC time: the fraction only when there is one, then +00:00
func TestUTCTimeIsSentWithPlus0000(t *testing.T) {
	for in, want := range map[time.Time]string{
		time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC):                   `"2026-11-05T09:00:00+00:00"`,
		time.Date(2026, 11, 5, 9, 0, 0, 120000000, time.UTC):           `"2026-11-05T09:00:00.120000+00:00"`,
		time.Date(2026, 11, 5, 10, 0, 0, 0, time.FixedZone("x", 3600)): `"2026-11-05T09:00:00+00:00"`,
	} {
		got, err := json.Marshal(db.UTCTime{Time: in})
		if err != nil || string(got) != want {
			t.Errorf("Marshal(%v) = %s, %v; want %s", in, got, err, want)
		}
	}
}

func TestUTCTimeRoundTripsThroughTheDatabase(t *testing.T) {
	conn, _ := migrated(t)
	moment := db.UTCTime{Time: time.Date(2026, 12, 2, 9, 0, 0, 500000000, time.UTC)}
	exec(t, conn, `INSERT INTO sources (id, kind, name, credential, last_success_at) VALUES (1, 'google_ical', 'x', 'v1:y', ?)`, moment)
	var got sql.Null[db.UTCTime]
	if err := conn.QueryRow("SELECT last_success_at FROM sources").Scan(&got); err != nil || !got.Valid || !got.V.Equal(moment.Time) {
		t.Errorf("read %v, %v; want %v", got, err, moment)
	}
	var text string
	conn.QueryRow("SELECT CAST(last_success_at AS TEXT) FROM sources").Scan(&text)
	if text != "2026-12-02 09:00:00.500000" {
		t.Errorf("stored %q", text)
	}
}

// In the API's document a time is a string, a date-time
func TestUTCTimeIsADateTimeInTheDocument(t *testing.T) {
	s := db.UTCTime{}.Schema(nil)
	if s.Type != "string" || s.Format != "date-time" {
		t.Fatalf("schema = %+v", s)
	}
}
