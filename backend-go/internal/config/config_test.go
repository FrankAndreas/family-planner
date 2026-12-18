package config_test

import (
	"testing"
	"time"

	"github.com/frankandreas/family-planner/backend-go/internal/config"
)

func zurich(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestWindowIs3MonthsBack13Ahead(t *testing.T) {
	start, end := config.Window(time.Date(2026, 11, 5, 12, 0, 0, 0, zurich(t)))
	if got, want := start.Format("2006-01-02"), "2026-08-05"; got != want {
		t.Errorf("start = %s, want %s", got, want)
	}
	if got, want := end.Format("2006-01-02"), "2027-12-05"; got != want {
		t.Errorf("end = %s, want %s", got, want)
	}
}

func TestWindowClampsToMonthEnd(t *testing.T) {
	start, end := config.Window(time.Date(2026, 5, 31, 0, 0, 0, 0, zurich(t)))
	if got, want := start.Format("2006-01-02"), "2026-02-28"; got != want {
		t.Errorf("start = %s, want %s", got, want)
	}
	if got, want := end.Format("2006-01-02"), "2027-06-30"; got != want {
		t.Errorf("end = %s, want %s", got, want)
	}
}

// The window is in the planner's zone, also for a moment given in another one
func TestWindowIsInThePlannersZone(t *testing.T) {
	start, end := config.Window(time.Date(2026, 11, 5, 23, 30, 0, 0, time.UTC)) // 00:30 on the 6th in Zurich
	if start.Location().String() != "Europe/Zurich" || end.Location().String() != "Europe/Zurich" {
		t.Errorf("zones %s and %s", start.Location(), end.Location())
	}
	if got, want := start.Format("2006-01-02 15:04"), "2026-08-06 00:30"; got != want {
		t.Errorf("start = %s, want %s", got, want)
	}
}

func TestEnvIsStrippedAndReadEveryTime(t *testing.T) {
	t.Setenv("PLANNER_TEST_VAR", "  value \n")
	if got := config.Env("PLANNER_TEST_VAR", "x"); got != "value" {
		t.Errorf("got %q", got)
	}
	t.Setenv("PLANNER_TEST_VAR", "")
	if got := config.Env("PLANNER_TEST_VAR", " fallback "); got != "fallback" {
		t.Errorf("empty: got %q", got)
	}
	// Python's (os.getenv(name) or default).strip(): a value of spaces is set, and strips to nothing
	t.Setenv("PLANNER_TEST_VAR", "   ")
	if got := config.Env("PLANNER_TEST_VAR", "fallback"); got != "" {
		t.Errorf("spaces: got %q", got)
	}
}

func TestDefaultLanguage(t *testing.T) {
	for value, want := range map[string]string{"": "de", "de": "de", "EN": "en", " en ": "en", "fr": "de"} {
		t.Setenv("DEFAULT_LANGUAGE", value)
		if got := config.DefaultLanguage(); got != want {
			t.Errorf("DEFAULT_LANGUAGE=%q: %s, want %s", value, got, want)
		}
	}
}

func TestDataDir(t *testing.T) {
	t.Setenv("DATA_DIR", "")
	if got := config.DataDir(); got != "./data" {
		t.Errorf("default: %q", got)
	}
	t.Setenv("DATA_DIR", "/srv/planner")
	if got := config.DataDir(); got != "/srv/planner" {
		t.Errorf("set: %q", got)
	}
}

func TestTZDefaultsToZurichAndAnUnknownOneIsRefused(t *testing.T) {
	t.Setenv("TZ", "")
	if got := config.TZ().String(); got != "Europe/Zurich" {
		t.Errorf("default: %s", got)
	}
	t.Setenv("TZ", "America/New_York")
	if got := config.TZ().String(); got != "America/New_York" {
		t.Errorf("set: %s", got)
	}
	if err := config.CheckTZ(); err != nil {
		t.Error(err)
	}
	t.Setenv("TZ", "Mars/Olympus")
	if err := config.CheckTZ(); err == nil {
		t.Error("an unknown TZ was accepted")
	}
}

func TestThemes(t *testing.T) {
	if got := config.Themes; len(got) != 3 || got[0] != "aurora" || got[1] != "light" || got[2] != "pastel" {
		t.Errorf("themes = %v", got)
	}
	if config.DefaultTheme != "aurora" {
		t.Errorf("default theme = %s", config.DefaultTheme)
	}
}
