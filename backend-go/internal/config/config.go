// Package config reads the backend's environment variables, with their defaults, as app/config.py does.
package config

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // the planner's zone, also where the system has none

	"github.com/frankandreas/family-planner/backend-go/internal/pytext"
)

// Themes are the looks of family-hub-theme this planner knows (the wall theme is one of them); unset means the default.
var Themes = []string{"aurora", "light", "pastel"}

// DefaultTheme is the look of a screen or person that has none picked.
const DefaultTheme = "aurora"

// Events are kept and shown from this many months back to this many ahead.
const (
	MonthsBack  = 3
	MonthsAhead = 13
)

// Env returns an environment variable, stripped; def is used when it is unset or empty. It reads the environment on
// every call, so tests can change it. (Python's `(os.getenv(name) or default).strip()`: a value of spaces is kept as
// set, and strips to nothing.)
func Env(name, def string) string {
	v := os.Getenv(name)
	if v == "" {
		v = def
	}
	return pytext.Strip(v)
}

// DataDir is where the backups and other files live.
func DataDir() string { return Env("DATA_DIR", "./data") }

// DefaultLanguage is the language of the screens (they have no login) and of people the hub has no language for: "en"
// or "de".
func DefaultLanguage() string {
	if strings.ToLower(Env("DEFAULT_LANGUAGE", "de")) == "en" {
		return "en"
	}
	return "de"
}

var zones sync.Map // name -> *time.Location

func load(name string) (*time.Location, error) {
	if loc, ok := zones.Load(name); ok {
		return loc.(*time.Location), nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("config: unknown time zone TZ=%q", name)
	}
	zones.Store(name, loc)
	return loc, nil
}

// TZ is the planner's time zone: TZ, Europe/Zurich unless set. An unknown name panics, as Python's ZoneInfo raises at
// every use: serve calls CheckTZ before anything else, so it never gets that far.
func TZ() *time.Location {
	loc, err := load(Env("TZ", "Europe/Zurich"))
	if err != nil {
		panic(err)
	}
	return loc
}

// CheckTZ is the start's check that TZ names a zone.
func CheckTZ() error {
	_, err := load(Env("TZ", "Europe/Zurich"))
	return err
}

// addMonths is Python's _add_months: the same day and time of day that many months on, the day cut to the month's end.
func addMonths(moment time.Time, months int) time.Time {
	index := moment.Year()*12 + int(moment.Month()) - 1 + months
	year, month := index/12, time.Month(index%12+1)
	day := min(moment.Day(), time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day())
	return time.Date(year, month, day, moment.Hour(), moment.Minute(), moment.Second(), moment.Nanosecond(), moment.Location())
}

// Window is the range of events the planner keeps: MonthsBack before now to MonthsAhead after, in the planner's zone.
func Window(now time.Time) (start, end time.Time) {
	now = now.In(TZ())
	return addMonths(now, -MonthsBack), addMonths(now, MonthsAhead)
}
