package db

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// storedLayout is how a datetime is stored (SQLAlchemy's layout, which all rows have): naive UTC, the fraction always
// present ("2026-12-14 10:16:47.000000" even at zero microseconds).
const storedLayout = "2006-01-02 15:04:05.000000"

// UTCTime is a datetime column: scanned from the stored text (naive UTC, with or without the fraction), written in the
// stored format, always as UTC, and sent in JSON as Python's isoformat() of an aware UTC time ("…+00:00").
type UTCTime struct{ time.Time }

// NullUTCTime is a nullable datetime column.
type NullUTCTime = sql.Null[UTCTime]

// Scan implements sql.Scanner. The driver may already have parsed a DATETIME column into a time.Time.
func (t *UTCTime) Scan(src any) error {
	switch v := src.(type) {
	case time.Time:
		t.Time = v.UTC()
	case string:
		return t.parse(v)
	case []byte:
		return t.parse(string(v))
	default:
		return fmt.Errorf("db.UTCTime: cannot scan %T", src)
	}
	return nil
}

func (t *UTCTime) parse(s string) error {
	// The fraction is optional when parsing: ".999999" accepts a missing one
	parsed, err := time.ParseInLocation("2006-01-02 15:04:05.999999", s, time.UTC)
	if err != nil {
		return fmt.Errorf("db.UTCTime: unreadable time in the database")
	}
	t.Time = parsed
	return nil
}

// Value implements driver.Valuer.
func (t UTCTime) Value() (driver.Value, error) {
	return t.UTC().Format(storedLayout), nil
}

// MarshalJSON is Python's datetime.isoformat() of an aware UTC time: no fraction when it is zero.
func (t UTCTime) MarshalJSON() ([]byte, error) {
	layout := "2006-01-02T15:04:05"
	if t.UTC().Nanosecond()/1000 != 0 {
		layout += ".000000"
	}
	return []byte(`"` + t.UTC().Format(layout) + `+00:00"`), nil
}

// Schema is a string in the API's document, as a date-time.
func (UTCTime) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString, Format: "date-time"}
}
